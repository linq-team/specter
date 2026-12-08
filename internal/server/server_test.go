package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/linq-team/specter/internal/config"
	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/ingest"
	"github.com/linq-team/specter/internal/metrics"
	"github.com/linq-team/specter/internal/summary"
	"github.com/linq-team/specter/internal/testutil"
)

// testCfg routes /v3/ on api.example.com to "partner", like an origin rule splitting one host.
var testCfg = func() *config.Config {
	c, err := config.Parse([]byte(`{
		"apis": [
			{"name": "partner", "label": "Partner API", "hosts": ["api.example.com"], "pathPrefixes": ["/v3/", "/v1/orders/"]},
			{"name": "api", "label": "API", "hosts": ["api.example.com"]},
			{"name": "payments", "hosts": ["payments.example.com"]}
		],
		"origin": {"lat": 38.9, "lon": -77.4, "label": "us-east-1"},
		"views": [{"name": "US", "bounds": [[-128, 23], [-65, 50]]}],
		"drilldowns": [{"label": "Logs", "url": "https://logs.example.com/?host={host}"}],
		"identityHeader": "X-Viewer", "maxViewers": 7
	}`))
	if err != nil {
		panic(err)
	}
	return c
}()

func handler(h *hub.Hub, static fs.FS, c *metrics.Counters, sum *summary.Store, live *Live) http.Handler {
	return Handler(Options{Hub: h, Static: static, Counters: c, Summary: sum, Live: live, Config: testCfg, Version: "v1.2.3"})
}

func setup(t *testing.T) (*httptest.Server, *hub.Hub, *metrics.Counters) {
	h := hub.New(10, 5, time.Hour, hub.Identity("", false))
	c := &metrics.Counters{}
	srv := httptest.NewServer(handler(h, fstest.MapFS{"index.html": {Data: []byte("<title>Specter</title>")}}, c, summary.New(1000, 1000), nil))
	t.Cleanup(srv.Close)
	return srv, h, c
}

func post(t *testing.T, srv *httptest.Server, path string, body []byte) int {
	resp, err := http.Post(srv.URL+path, "application/x-ndjson", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func line(extra string) string {
	return `{"ClientRequestHost":"api.example.com","ClientLatitude":"51.5","ClientLongitude":"-0.12",` +
		`"ClientASN":2856,"EdgeColoCode":"LHR","EdgeResponseStatus":200` + extra + "}"
}

func viewer(t *testing.T, srv *httptest.Server, h *hub.Hub) (*websocket.Conn, context.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	testutil.WaitFor(t, func() bool { return h.Count() == 1 })
	return c, ctx
}

func TestIngestTooLarge(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	if code := post(t, srv, "/ingest", make([]byte, maxBody+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code %d", code)
	}
}

func TestIngestCorruptGzip(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	if code := post(t, srv, "/ingest", append([]byte{0x1f, 0x8b}, "junk"...)); code != http.StatusBadRequest {
		t.Fatalf("code %d", code)
	}
}

func TestValidationProbe(t *testing.T) {
	t.Parallel()
	srv, _, c := setup(t)
	if code := post(t, srv, "/ingest", testutil.Gzip(`{"content":"tests"}`)); code != 200 {
		t.Fatalf("code %d", code)
	}
	if c.Batches.Load("logpush") != 0 || c.Records.Load("logpush") != 0 {
		t.Fatal("probe must not count as ingest")
	}
}

func TestOnlyExactIngestPath(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	for _, p := range []string{"/ingest/", "/ingest/x", "/INGEST"} {
		if code := post(t, srv, p, testutil.Gzip(line(""))); code < 400 {
			t.Fatalf("%s: code %d", p, code)
		}
	}
}

func TestIngestPublishes(t *testing.T) {
	t.Parallel()
	srv, h, cnt := setup(t)
	c, ctx := viewer(t, srv, h)
	body := strings.Join([]string{
		line(``),
		line(`,"SecurityAction":"block","EdgeResponseStatus":403`),
		line(`,"ClientLatitude":""`),
		line(`,"ClientRequestHost":"other.example"`),
		"garbage",
	}, "\n")
	if code := post(t, srv, "/ingest", testutil.Gzip(body)); code != 204 {
		t.Fatalf("code %d", code)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(msg, []byte("other.example")) {
		t.Fatalf("leaked a non-allowlisted host: %s", msg)
	}
	var b event.Batch
	if err := json.Unmarshal(msg, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Events) != 2 || b.Totals != (event.Totals{OK: 2, Mitigated: 1}) {
		t.Fatalf("batch %+v", b)
	}
	if cnt.Batches.Load("logpush") != 1 || cnt.Records.Load("logpush") != 3 {
		t.Fatalf("counters batches %d records %d", cnt.Batches.Load("logpush"), cnt.Records.Load("logpush"))
	}
}

func TestEmptyEventsSerializeAsArray(t *testing.T) {
	t.Parallel()
	srv, h, _ := setup(t)
	c, ctx := viewer(t, srv, h)
	if code := post(t, srv, "/ingest", testutil.Gzip(line(`,"ClientLatitude":""`))); code != 204 {
		t.Fatalf("code %d", code)
	}
	_, msg, err := c.Read(ctx)
	if err != nil || !bytes.Contains(msg, []byte(`"events":[]`)) {
		t.Fatalf("%s %v", msg, err)
	}
}

func TestHealthStaticAndHeaders(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	for path, want := range map[string]string{"/healthz": "ok", "/": "Specter"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, b)
		}
		for _, h := range securityHeaders {
			if got := resp.Header.Get(h[0]); got != h[1] {
				t.Fatalf("%s: %s %q", path, h[0], got)
			}
		}
	}
}

func TestIngestEscapedPathRejected(t *testing.T) {
	t.Parallel()
	srv, _, c := setup(t)
	if code := post(t, srv, "/%69ngest", testutil.Gzip(line(""))); code != http.StatusNotFound {
		t.Fatalf("code %d", code)
	}
	if c.Batches.Load("logpush") != 0 || c.Records.Load("logpush") != 0 {
		t.Fatalf("counted: %d batches, %d records", c.Batches.Load("logpush"), c.Records.Load("logpush"))
	}
}

func TestStaticRevalidatesWithETag(t *testing.T) {
	t.Parallel()
	static := fstest.MapFS{"app.js": {Data: []byte("v1")}}
	srv := httptest.NewServer(handler(hub.New(1, 1, time.Hour, hub.Identity("", false)), static, &metrics.Counters{}, summary.New(1, 1), nil))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/app.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	tag := res.Header.Get("ETag")
	if tag == "" || res.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("etag %q cache-control %q", tag, res.Header.Get("Cache-Control"))
	}
	req, _ := http.NewRequest("GET", srv.URL+"/app.js", nil)
	req.Header.Set("If-None-Match", tag)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("status %d", res.StatusCode)
	}
	// A different build must get a different tag.
	srv2 := httptest.NewServer(handler(hub.New(1, 1, time.Hour, hub.Identity("", false)), fstest.MapFS{"app.js": {Data: []byte("v2")}}, &metrics.Counters{}, summary.New(1, 1), nil))
	defer srv2.Close()
	res, err = http.Get(srv2.URL + "/app.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("ETag") == tag {
		t.Fatal("etag did not change with content")
	}
}

func TestIngestAllBadLinesIs400(t *testing.T) {
	t.Parallel()
	srv, _, c := setup(t)
	if code := post(t, srv, "/ingest", testutil.Gzip("garbage\nmore garbage\n")); code != http.StatusBadRequest {
		t.Fatalf("code %d", code)
	}
	if c.Batches.Load("logpush") != 0 {
		t.Fatal("broken batch counted")
	}
}

// A batch that breaks after records were counted is accepted: a 4xx would make Logpush resend
// it and count the head twice. One that breaks before any is refused, so Logpush retries it.
func TestIngestCutShortKeepsTheHead(t *testing.T) {
	t.Parallel()
	srv, _, c := setup(t)
	full := testutil.Gzip(strings.Repeat(line("")+"\n", 100))
	if code := post(t, srv, "/ingest", full[:len(full)-6]); code != http.StatusNoContent { // gzip trailer cut
		t.Fatalf("code %d", code)
	}
	if c.Records.Load("logpush") != 100 || c.Batches.Load("logpush") != 1 || c.Truncated.Load() != 1 {
		t.Fatalf("records %d batches %d truncated %d", c.Records.Load("logpush"), c.Batches.Load("logpush"), c.Truncated.Load())
	}
	other := testutil.Gzip(strings.Repeat(line(`,"ClientRequestHost":"other.example"`)+"\n", 100))
	if code := post(t, srv, "/ingest", other[:len(other)-6]); code != http.StatusBadRequest { // nothing counted
		t.Fatalf("code %d", code)
	}
	var q summary.Response
	if _, b := get(t, srv.URL+"/api/summary?minutes=30"); json.Unmarshal(b, &q) != nil || q.Total != 100 || c.Truncated.Load() != 1 {
		t.Fatalf("total %d truncated %d", q.Total, c.Truncated.Load())
	}
}

func TestIngestTotalsExactWhileEventsCapped(t *testing.T) {
	t.Parallel()
	srv, h, _ := setup(t)
	c, ctx := viewer(t, srv, h)
	c.SetReadLimit(1 << 20)
	var lines []string
	for range 3000 {
		lines = append(lines, line(""))
	}
	for range 2500 {
		lines = append(lines, line(`,"EdgeResponseStatus":500,"OriginResponseStatus":500`))
	}
	for range 7 {
		lines = append(lines, line(`,"EdgeResponseStatus":502`))
	}
	if code := post(t, srv, "/ingest", testutil.Gzip(strings.Join(lines, "\n"))); code != 204 {
		t.Fatalf("code %d", code)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var b event.Batch
	if err := json.Unmarshal(msg, &b); err != nil {
		t.Fatal(err)
	}
	if b.Totals != (event.Totals{OK: 3000, ServerError: 2500, EdgeError: 7}) {
		t.Fatalf("totals %+v", b.Totals)
	}
	n := map[event.Outcome]int{}
	for _, e := range b.Events {
		n[e.Outcome]++
	}
	if b.Live || len(b.Events) != maxLive || n[event.OK] != maxLive/10 || n[event.ServerError] == 0 {
		t.Fatalf("events %d by outcome %v", len(b.Events), n)
	}
}

func TestIngestBusyIs503(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	var writers []*io.PipeWriter
	for range ingestConcurrency {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		go func() {
			if resp, err := http.Post(srv.URL+"/ingest", "application/x-ndjson", pr); err == nil {
				resp.Body.Close()
			}
		}()
		pw.Write([]byte(line("") + "\n"))
	}
	// Both slow uploads hold a slot once their handlers start; then the next one is refused.
	testutil.WaitFor(t, func() bool { return post(t, srv, "/ingest", testutil.Gzip(line(""))) == http.StatusServiceUnavailable })
	for _, pw := range writers {
		pw.Close()
	}
	testutil.WaitFor(t, func() bool { return post(t, srv, "/ingest", testutil.Gzip(line(""))) == http.StatusNoContent })
}

func get(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestSummaryCountsEveryAllowlistedRecord(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	body := strings.Join([]string{
		line(``),
		line(`,"EdgeResponseStatus":522,"OriginResponseStatus":0`),
		line(`,"ClientLatitude":""`),
		line(`,"ClientRequestHost":"other.example"`),
	}, "\n")
	if code := post(t, srv, "/ingest", testutil.Gzip(body)); code != 204 {
		t.Fatalf("code %d", code)
	}
	resp, b := get(t, srv.URL+"/api/summary?minutes=5&api=api&colo=lhr")
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "private, no-store" ||
		resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Content-Security-Policy") != csp {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	var q summary.Response
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatal(err)
	}
	if q.Total != 3 || q.WindowMinutes != 5 || q.ByOutcome.EdgeError != 1 || q.Statuses["522"] != 1 || q.Filter.Colo != "LHR" {
		t.Fatalf("%s", b)
	}
	if bytes.Contains(b, []byte("other.example")) {
		t.Fatalf("leaked a non-allowlisted host: %s", b)
	}
}

func TestSummaryPathsAreNormalized(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	raw := `,"EdgeResponseStatus":500,"OriginResponseStatus":500,"ClientRequestMethod":"POST","ClientRequestPath":"/v1/messages/+15551234567?key=secret"`
	if code := post(t, srv, "/ingest", testutil.Gzip(strings.Repeat(line(raw)+"\n", 25))); code != 204 {
		t.Fatalf("code %d", code)
	}
	_, b := get(t, srv.URL+"/api/summary?api=api")
	if !bytes.Contains(b, []byte(`"paths":[{"path":"POST /v1/messages/:id","total":25,"errors":25,"statuses":{"500":25}}]`)) ||
		!bytes.Contains(b, []byte(`"top_paths":[{"path":"POST /v1/messages/:id"`)) || bytes.Contains(b, []byte("5551234567")) ||
		bytes.Contains(b, []byte("secret")) {
		t.Fatalf("%s", b)
	}
}

func TestSummaryParams(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	bad := []string{
		"minutes=0", "minutes=31", "minutes=x", "minutes=1.5", "api=foo", "api=PARTNER", "colo=A", "colo=MIAMI", "colo=L%21X",
		"asn=-1", "asn=x", "asn=4294967296", "lat=1", "lon=1", "lat=91&lon=0", "lat=0&lon=181",
		"lat=NaN&lon=0", "lat=x&lon=1", "lat=Inf&lon=1",
	}
	for _, q := range bad {
		if resp, b := get(t, srv.URL+"/api/summary?"+q); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, resp.StatusCode, b)
		}
	}
	resp, b := get(t, srv.URL+"/api/summary?minutes=30&api=payments&colo=DEN&asn=7922&lat=39.7&lon=-104.9")
	if resp.StatusCode != 200 || !bytes.Contains(b, []byte(`"filter":{"api":"payments","colo":"DEN","asn":7922,"lat":39.7,"lon":-104.9}`)) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if resp, b := get(t, srv.URL+"/api/summary"); resp.StatusCode != 200 || !bytes.Contains(b, []byte(`"window_minutes":15`)) {
		t.Fatalf("default: %d %s", resp.StatusCode, b)
	}
}

func TestSummaryOnlyExactPath(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	for _, p := range []string{"/api/summary/", "/api/%73ummary", "/api/summary/x", "/API/summary"} {
		if resp, _ := get(t, srv.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if code := post(t, srv, "/api/summary", nil); code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", code)
	}
}

func TestStaticGzip(t *testing.T) {
	t.Parallel()
	js := strings.Repeat("console.log('specter');\n", 200)
	static := fstest.MapFS{"app.js": {Data: []byte(js)}, "tiny.css": {Data: []byte("a{}")}}
	srv := httptest.NewServer(handler(hub.New(1, 1, time.Hour, hub.Identity("", false)), static, &metrics.Counters{}, summary.New(1, 1), nil))
	defer srv.Close()
	// No transparent decompression, so the test sees the bytes on the wire.
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	fetch := func(path, enc, etag string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if enc != "" {
			req.Header.Set("Accept-Encoding", enc)
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res, b
	}

	res, b := fetch("/app.js", "deflate, gzip, br", "")
	if res.Header.Get("Content-Encoding") != "gzip" || res.Header.Get("Vary") != "Accept-Encoding" ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") || res.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("headers %v", res.Header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != js || len(b) >= len(js) {
		t.Fatalf("gzip body: %d bytes, round trip ok %v", len(b), string(plain) == js)
	}
	gzTag := res.Header.Get("ETag")

	res, b = fetch("/app.js", "", "")
	if res.Header.Get("Content-Encoding") != "" || string(b) != js || res.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("identity: %v %d bytes", res.Header, len(b))
	}
	idTag := res.Header.Get("ETag")
	if gzTag == "" || idTag == "" || gzTag == idTag {
		t.Fatalf("etags gzip %q identity %q", gzTag, idTag)
	}
	if res, _ = fetch("/app.js", "gzip;q=0", ""); res.Header.Get("Content-Encoding") != "" {
		t.Fatal("q=0 must refuse gzip")
	}
	if res, _ = fetch("/app.js", "gzip", gzTag); res.StatusCode != http.StatusNotModified {
		t.Fatalf("gzip 304: %d", res.StatusCode)
	}
	if res, _ = fetch("/app.js", "", idTag); res.StatusCode != http.StatusNotModified {
		t.Fatalf("identity 304: %d", res.StatusCode)
	}
	// A cached identity copy must not validate as the gzip variant.
	if res, _ = fetch("/app.js", "gzip", idTag); res.StatusCode != http.StatusOK {
		t.Fatalf("cross-variant: %d", res.StatusCode)
	}
	// Too small to gain 10%: served as is.
	if res, b = fetch("/tiny.css", "gzip", ""); res.Header.Get("Content-Encoding") != "" || string(b) != "a{}" {
		t.Fatalf("tiny: %v %q", res.Header, b)
	}
}

// SPECTER_INGEST_TOKEN holds one token or several separated by commas (rotation, one per sender).
func TestIngestToken(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tokens string
		auth   map[string]int // Authorization header -> status
	}{
		"one token": {"s3cret", map[string]int{
			"": 401, "Bearer wrong": 401, "Bearer s3cret2": 401, "Basic s3cret": 401, "s3cret": 401, "Bearer": 401,
			"Bearer s3cret": 204, "bearer s3cret": 204, "Bearer  s3cret": 204,
		}},
		"two tokens": {"old-token,new-token", map[string]int{
			"Bearer old-token": 204, "Bearer new-token": 204,
			"Bearer old-token,new-token": 401, "Bearer wrong": 401, "": 401,
		}},
		"spaces around each": {" old-token ,\tnew-token ", map[string]int{
			"Bearer old-token": 204, "Bearer new-token": 204, "Bearer wrong": 401,
		}},
		"empty entries ignored": {",old-token,, ,new-token,", map[string]int{
			"Bearer old-token": 204, "Bearer new-token": 204, "Bearer": 401, "Bearer ,": 401, "Bearer wrong": 401,
		}},
		"prefix of another": {"abcdef,abc", map[string]int{
			"Bearer abc": 204, "Bearer abcdef": 204, "Bearer ab": 401, "Bearer abcd": 401, "Bearer abcdefg": 401,
		}},
		// main refuses to start with this value; the handler alone still fails closed.
		"only commas": {" , ,", map[string]int{"": 401, "Bearer": 401, "Bearer ,": 401, "Bearer wrong": 401}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(Handler(Options{
				Hub: hub.New(1, 1, time.Hour, hub.Identity("", false)), Static: fstest.MapFS{}, Counters: &metrics.Counters{},
				Summary: summary.New(10, 10), Config: testCfg, IngestToken: c.tokens,
			}))
			defer srv.Close()
			for auth, want := range c.auth {
				req, _ := http.NewRequest("POST", srv.URL+"/ingest", bytes.NewReader(testutil.Gzip(line(""))))
				if auth != "" {
					req.Header.Set("Authorization", auth)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != want {
					t.Errorf("%q: %d, want %d", auth, res.StatusCode, want)
				}
			}
		})
	}
}

func TestIngestGenericFormat(t *testing.T) {
	t.Parallel()
	srv, h, cnt := setup(t)
	c, ctx := viewer(t, srv, h)
	ts := time.Now().UnixMilli()
	body := strings.Join([]string{
		fmt.Sprintf(`{"ts":%d,"host":"API.example.com","path":"/v3/chats/1","method":"GET","status":200,"lat":51.5,"lon":-0.12,"colo":"LHR","asn":2856}`, ts),
		fmt.Sprintf(`{"ts":%d,"host":"api.example.com","status":403,"lat":51.5,"lon":-0.12,"blocked":true}`, ts),
		fmt.Sprintf(`{"ts":%d,"host":"api.example.com","status":502,"origin_status":0,"lat":51.5,"lon":-0.12}`, ts),
		fmt.Sprintf(`{"ts":%d,"host":"api.example.com","status":603,"lat":51.5,"lon":-0.12}`, ts), // SIP Decline
		fmt.Sprintf(`{"ts":%d,"host":"other.example","status":200,"lat":1,"lon":1}`, ts),
		`{"host":"api.example.com","status":200,"lat":1,"lon":1}`, // no ts: bad
	}, "\n")
	if code := post(t, srv, "/ingest?format=generic", testutil.Gzip(body)); code != 204 {
		t.Fatalf("code %d", code)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var b event.Batch
	if err := json.Unmarshal(msg, &b); err != nil {
		t.Fatal(err)
	}
	if b.Totals != (event.Totals{OK: 1, ClientError: 1, Mitigated: 1, EdgeError: 1}) || len(b.Events) != 4 || cnt.Records.Load("generic") != 4 {
		t.Fatalf("batch %+v records %d", b, cnt.Records.Load("generic"))
	}
	apis := map[string]int{}
	for _, e := range b.Events {
		apis[e.API]++
	}
	if apis["partner"] != 1 || apis["api"] != 3 {
		t.Fatalf("apis %v", apis)
	}
	var q summary.Response
	if _, sb := get(t, srv.URL+"/api/summary?minutes=5&api=api"); json.Unmarshal(sb, &q) != nil ||
		q.Statuses["603"] != 1 || q.ByOutcome.ClientError != 1 || q.ByOutcome.EdgeError != 1 {
		t.Fatalf("summary %s", sb)
	}
	if code := post(t, srv, "/ingest?format=syslog", testutil.Gzip(body)); code != http.StatusBadRequest {
		t.Fatalf("unknown format: %d", code)
	}
	if code := post(t, srv, "/ingest?format=generic", testutil.Gzip(line(""))); code != http.StatusBadRequest {
		t.Fatalf("logpush line as generic: %d", code)
	}
}

func TestPublicConfig(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	resp, b := get(t, srv.URL+"/config.json")
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "private, no-cache" || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	want := `{"title":"Specter","version":"v1.2.3","apis":[{"name":"partner","label":"Partner API","host":"api.example.com"},{"name":"api","label":"API","host":"api.example.com"},{"name":"payments","label":"payments","host":"payments.example.com"}],"links":[],` +
		`"origin":{"lat":38.9,"lon":-77.4,"label":"us-east-1"},"views":[{"name":"US","bounds":[[-128,23],[-65,50]]}],` +
		`"drilldowns":[{"label":"Logs","url":"https://logs.example.com/?host={host}"}]}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	for _, p := range []string{"/config%2Ejson", "/config.json/"} {
		if resp, _ := get(t, srv.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func TestLagIgnoresMissingTimestamps(t *testing.T) {
	t.Parallel()
	srv, _, c := setup(t)
	if code := post(t, srv, "/ingest", testutil.Gzip(line(""))); code != http.StatusNoContent {
		t.Fatalf("code %d", code)
	}
	if lag := c.LogpushLagMs.Load(); lag != 0 {
		t.Fatalf("lag %d ms for a batch with no timestamps", lag)
	}
}

// otlpLog is one OTLP JSON log record at now, with a body and attributes given as key and JSON AnyValue pairs.
func otlpLog(body string, attrs ...string) string {
	var kvs []string
	for i := 0; i+1 < len(attrs); i += 2 {
		kvs = append(kvs, fmt.Sprintf(`{"key":%q,"value":%s}`, attrs[i], attrs[i+1]))
	}
	return fmt.Sprintf(`{"timeUnixNano":"%d","body":{"stringValue":%q},"attributes":[%s]}`, time.Now().UnixNano(), body, strings.Join(kvs, ","))
}

func otlpBody(records ...string) []byte {
	return []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"specter.host","value":{"stringValue":"api.example.com"}}]},` +
		`"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`)
}

var located = []string{"geo.location.lat", `{"doubleValue":51.5}`, "geo.location.lon", `{"doubleValue":-0.12}`}

func status(code int, extra ...string) string {
	return otlpLog("", append(append([]string{"specter.status", fmt.Sprintf(`{"intValue":"%d"}`, code)}, located...), extra...)...)
}

func postOTLP(t *testing.T, srv *httptest.Server, ctype, encoding string, body []byte) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/ingest?format=otlp", bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Content-Encoding", encoding)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestIngestOTLP(t *testing.T) {
	t.Parallel()
	srv, h, cnt := setup(t)
	c, ctx := viewer(t, srv, h)
	body := otlpBody(
		status(200, "specter.path", `{"stringValue":"/v3/chats/1"}`, "specter.method", `{"stringValue":"GET"}`),
		status(603),
		status(502, "specter.origin_status", `{"intValue":"0"}`),
		status(200, "specter.host", `{"stringValue":"other.example"}`),
	)
	res, b := postOTLP(t, srv, "application/json", "gzip", testutil.Gzip(string(body)))
	if res.StatusCode != 200 || b != "{}" || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %q %v", res.StatusCode, b, res.Header)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var batch event.Batch
	if err := json.Unmarshal(msg, &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Totals != (event.Totals{OK: 1, ClientError: 1, EdgeError: 1}) || len(batch.Events) != 3 || cnt.Records.Load("otlp") != 3 {
		t.Fatalf("batch %+v records %d", batch, cnt.Records.Load("otlp"))
	}
	var q summary.Response
	if _, sb := get(t, srv.URL+"/api/summary?minutes=5&api=api"); json.Unmarshal(sb, &q) != nil || q.Statuses["603"] != 1 || q.ByOutcome.EdgeError != 1 {
		t.Fatalf("summary %s", sb)
	}

	partial := `{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"log records need a time, a host, a status from 100 to 699 and a location; see Specter's docs/sources.md"}}`
	for _, c := range []struct {
		name, ctype, encoding string
		body                  []byte
		code                  int
		want                  string
	}{
		{"charset", "application/json; charset=utf-8", "", otlpBody(status(200)), 200, "{}"},
		{"empty body", "application/json", "", nil, 200, "{}"},
		{"no API matches", "application/json", "", otlpBody(status(200, "specter.host", `{"stringValue":"other.example"}`)), 200, "{}"},
		{"one bad", "application/json", "", otlpBody(status(200), otlpLog("no status", located...)), 200, partial},
		{"one bad, none matched", "application/json", "", otlpBody(status(200, "specter.host", `{"stringValue":"other.example"}`), otlpLog("", located...)), 200, partial},
		{"all bad", "application/json", "", otlpBody(otlpLog("", located...)), 400, `{"message":"no parsable records"}`},
		{"broken JSON", "application/json", "", []byte(`{"resourceLogs":[`), 400, `{"message":"bad body"}`},
		{"over the cap", "application/json", "", bytes.Repeat([]byte(" "), maxOTLP+1), 413, `{"message":"too large"}`},
		{"protobuf", "application/x-protobuf", "", []byte{0x0a, 0x00}, 415, `{"message":"OTLP/HTTP JSON only: set the exporter's encoding to json"}`},
		{"no content type", "", "", otlpBody(status(200)), 415, `{"message":"OTLP/HTTP JSON only: set the exporter's encoding to json"}`},
		{"zstd", "application/json", "zstd", otlpBody(status(200)), 415, `{"message":"use gzip or no compression"}`},
	} {
		res, b := postOTLP(t, srv, c.ctype, c.encoding, c.body)
		if res.StatusCode != c.code || b != c.want || res.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s %q", c.name, res.StatusCode, b, res.Header.Get("Content-Type"))
		}
	}
}

func TestIngestOTLPTokenAndBusy(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(Handler(Options{
		Hub: hub.New(1, 1, time.Hour, hub.Identity("", false)), Static: fstest.MapFS{}, Counters: &metrics.Counters{},
		Summary: summary.New(10, 10), Config: testCfg, IngestToken: "s3cret",
	}))
	defer srv.Close()
	res, b := postOTLP(t, srv, "application/json", "", otlpBody(status(200)))
	if res.StatusCode != 401 || b != `{"message":"unauthorized"}` || res.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("%d %s %v", res.StatusCode, b, res.Header)
	}

	busy := &app{Options: Options{Config: testCfg}, slots: make(chan struct{}, ingestConcurrency)}
	for range ingestConcurrency {
		busy.slots <- struct{}{}
	}
	req := httptest.NewRequest("POST", "/ingest?format=otlp", bytes.NewReader(otlpBody(status(200))))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	busy.serveIngest(w, req)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"message":"busy"}` || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("%d %s %v", w.Code, w.Body, w.Header())
	}
}

// For OTLP, Specter reads only the attributes it maps: the body and every other attribute are
// dropped before anything is stored or sent, and the path is normalized like any other.
func TestOTLPKeepsOnlyMappedFields(t *testing.T) {
	t.Parallel()
	srv, h, _ := setup(t)
	c, ctx := viewer(t, srv, h)
	rec := status(500, "specter.method", `{"stringValue":"POST"}`,
		"specter.path", `{"stringValue":"/v1/call/+15555550123"}`,
		"client.address", `{"stringValue":"192.0.2.10"}`,
		"user.phone", `{"stringValue":"+15555550123"}`,
		"app.note", `{"stringValue":"Call-ID a84b4c76e66710@pc33.example.com"}`)
	rec = strings.Replace(rec, `"body":{"stringValue":""}`, `"body":{"stringValue":"call from +15555550123 at 192.0.2.10"}`, 1)
	if res, b := postOTLP(t, srv, "application/json", "", otlpBody(rec)); res.StatusCode != 200 || b != "{}" {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, sum := get(t, srv.URL+"/api/summary?minutes=5&api=api")
	for _, out := range [][]byte{msg, sum} {
		for _, secret := range []string{"15555550123", "192.0.2.10", "pc33.example.com"} {
			if bytes.Contains(out, []byte(secret)) {
				t.Fatalf("%s leaked: %s", secret, out)
			}
		}
	}
	if !bytes.Contains(sum, []byte(`"path":"POST /v1/call/:id"`)) {
		t.Fatalf("endpoint not normalized: %s", sum)
	}
}

// raceBuild reports a -race test binary, where sync.Pool drops items on purpose and allocation counts mean little.
func raceBuild() bool {
	bi, ok := debug.ReadBuildInfo()
	return ok && slices.Contains(bi.Settings, debug.BuildSetting{Key: "-race", Value: "true"})
}

// An OTLP body is held whole, so decoding the worst body at the cap must stay small: two at once,
// plus the summary's worst case, fit the chart's 512Mi (docs/architecture.md, Memory bounds).
// make test runs this without -race.
func TestOTLPMemoryAtTheCap(t *testing.T) {
	if raceBuild() {
		t.Skip("needs a build without -race")
	}
	fill := func(head, unit, tail string) []byte {
		n := (maxOTLP - len(head) - len(tail)) / len(unit)
		return []byte(head + strings.TrimSuffix(strings.Repeat(unit, n), ",") + tail)
	}
	for name, doc := range map[string][]byte{
		"empty records":     fill(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[`, `{},`, `]}]}]}`),
		"tiny attributes":   fill(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[`, `{"attributes":[{"key":"a","value":{}}]},`, `]}]}]}`),
		"empty attributes":  fill(`{"resourceLogs":[{"resource":{"attributes":[`, `{},`, `]}}]}`),
		"empty resources":   fill(`{"resourceLogs":[`, `{},`, `]}`),
		"located records":   fill(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[`, otlpLog("", located...)+",", `]}]}]}`),
		"records gzip-bomb": testutil.Gzip(string(fill(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[`, `{},`, `]}]}]}`))),
	} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := ingest.OTLPLogs(bytes.NewReader(doc), maxOTLP, func(event.Record) {})
		runtime.ReadMemStats(&after)
		if total := after.TotalAlloc - before.TotalAlloc; err != nil || total > 64<<20 {
			t.Errorf("%s: allocated %d MiB, err %v", name, total>>20, err)
		}
	}
}
