package event

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// t0 is any fixed "now" for tests that do not care about request times.
var t0 = time.Unix(1791946966, 0)

func rec(t *testing.T, js string) Record {
	t.Helper()
	base := `{"ClientRequestHost":"api.example.com","ClientLatitude":"33.7490","ClientLongitude":"-84.3880",` +
		`"ClientASN":16509,"EdgeColoCode":"ATL","EdgeResponseStatus":200,"SecurityAction":""}`
	var r Record
	if err := json.Unmarshal([]byte(base), &r); err != nil {
		t.Fatal(err)
	}
	if js != "" {
		if err := json.Unmarshal([]byte(js), &r); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestEventMapsAndRounds(t *testing.T) {
	t.Parallel()
	e, ok := rec(t, "").Event("partner", t0)
	want := Event{Lat: 33.7, Lon: -84.4, API: "partner", Outcome: OK, Colo: "ATL", ASN: 16509, Status: 200}
	if !ok || e != want {
		t.Fatalf("got %+v %v, want %+v", e, ok, want)
	}
}

func TestStatusJSON(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"522", "699"} {
		e, _ := rec(t, `{"EdgeResponseStatus":`+s+`}`).Event("partner", t0)
		if b, _ := json.Marshal(e); !strings.Contains(string(b), `"s":`+s) {
			t.Errorf("status %s missing: %s", s, b)
		}
	}
	for _, js := range []string{`{"EdgeResponseStatus":0}`, `{"EdgeResponseStatus":700}`, `{"EdgeResponseStatus":1000}`} {
		e, _ := rec(t, js).Event("partner", t0)
		if b, _ := json.Marshal(e); strings.Contains(string(b), `"s"`) {
			t.Errorf("%s: non 3-digit status should be omitted: %s", js, b)
		}
	}
}

func TestOutcome(t *testing.T) {
	t.Parallel()
	cases := map[string]Outcome{
		`{"EdgeResponseStatus":401}`:                                     ClientError,
		`{"SecurityAction":"block","EdgeResponseStatus":403}`:            Mitigated,
		`{"SecurityAction":"managedChallenge","EdgeResponseStatus":200}`: Mitigated,
		`{"SecurityAction":"log"}`:                                       OK,
		`{"EdgeResponseStatus":502,"OriginResponseStatus":0}`:            EdgeError,
		`{"EdgeResponseStatus":502,"OriginResponseStatus":502}`:          ServerError,
		`{"EdgeResponseStatus":503,"OriginResponseStatus":200}`:          ServerError,
		`{"SecurityActions":["log","block"],"EdgeResponseStatus":403}`:   Mitigated,
		`{"SecurityActions":["log"],"EdgeResponseStatus":200}`:           OK,
		`{"SecurityActions":["challenge"],"EdgeResponseStatus":502}`:     Mitigated,
		`{"EdgeResponseStatus":404,"OriginResponseStatus":0}`:            ClientError,
		`{"EdgeResponseStatus":603,"OriginResponseStatus":603}`:          ClientError, // SIP Decline: the callee's answer
		`{"EdgeResponseStatus":600,"OriginResponseStatus":0}`:            ClientError,
		`{"EdgeResponseStatus":599,"OriginResponseStatus":0}`:            EdgeError,
		`{"EdgeResponseStatus":700,"OriginResponseStatus":0}`:            EdgeError,
		`{"SecurityAction":"block","EdgeResponseStatus":603}`:            Mitigated,
	}
	for js, want := range cases {
		if got := rec(t, js).Outcome(); got != want {
			t.Errorf("%s: got %s, want %s", js, got, want)
		}
	}
}

func TestCoordAcceptsNumbersAndRejectsGarbage(t *testing.T) {
	t.Parallel()
	if e, ok := rec(t, `{"ClientLatitude":51.5,"ClientLongitude":-0.12}`).Event("x", t0); !ok || e.Lat != 51.5 {
		t.Fatalf("numeric coords: %+v %v", e, ok)
	}
	var c Coord
	_ = json.Unmarshal([]byte(`"abc"`), &c)
	if !math.IsNaN(float64(c)) {
		t.Fatal("garbage coord should be NaN")
	}
}

func TestEventUnlocated(t *testing.T) {
	t.Parallel()
	for _, js := range []string{
		`{"ClientLatitude":"","ClientLongitude":""}`,
		`{"ClientLatitude":"0","ClientLongitude":"0"}`,
		`{"ClientLatitude":"91","ClientLongitude":"10"}`,
		`{"ClientLatitude":"abc"}`,
		`{"ClientLatitude":null}`,
	} {
		if e, ok := rec(t, js).Event("partner", t0); ok || e.Outcome != OK || e.Colo != "ATL" || e.Lat != 0 {
			t.Errorf("%s: should count but not be drawable: %+v", js, e)
		}
	}
	var missing Record
	_ = json.Unmarshal([]byte(`{"ClientRequestHost":"api.example.com"}`), &missing)
	if _, ok := missing.Event("partner", t0); ok {
		t.Error("missing coordinates should not be drawable")
	}
}

func ev(o Outcome, asn int64) Event { return Event{ASN: asn, Outcome: o} }

func count(es []Event, o Outcome) (n int) {
	for _, e := range es {
		if e.Outcome == o {
			n++
		}
	}
	return n
}

func TestCap(t *testing.T) {
	t.Parallel()
	small := []Event{ev(OK, 0), ev(Mitigated, 1)}
	if got := Cap(small, 10); len(got) != 2 {
		t.Fatal("under cap should be unchanged")
	}
	var big []Event
	for i := int64(0); i < 1000; i++ {
		big = append(big, ev(OK, i))
	}
	for i := 0; i < 10; i++ {
		big = append(big, ev(Mitigated, 0))
	}
	out := Cap(big, 100)
	if len(out) != 100 || count(out, Mitigated) != 10 {
		t.Fatalf("len %d mitigated %d", len(out), count(out, Mitigated))
	}
	var lastOK int64
	for _, e := range out {
		if e.Outcome == OK {
			lastOK = e.ASN
		}
	}
	if lastOK < 900 {
		t.Fatalf("ok not spread: last %d", lastOK)
	}
}

func TestCapStridesNonOKAndReservesOK(t *testing.T) {
	t.Parallel()
	var es []Event
	for i := int64(0); i < 1000; i++ {
		es = append(es, ev(ServerError, i))
	}
	for i := int64(0); i < 50; i++ {
		es = append(es, ev(OK, i))
	}
	out := Cap(es, 100)
	if len(out) != 100 || count(out, OK) != 10 || count(out, ServerError) != 90 {
		t.Fatalf("len %d ok %d err %d", len(out), count(out, OK), count(out, ServerError))
	}
	var last int64
	for _, e := range out {
		if e.Outcome == ServerError {
			last = e.ASN
		}
	}
	if last < 900 {
		t.Fatalf("non-ok kept in arrival order, last %d", last)
	}
	var errs []Event
	for i := 0; i < 50; i++ {
		errs = append(errs, ev(ServerError, 0))
	}
	if len(Cap(errs, 20)) != 20 {
		t.Fatal("non-ok overflow should be capped")
	}
}

func TestTotalsJSON(t *testing.T) {
	t.Parallel()
	var tot Totals
	tot.Add(OK, 2)
	tot.Add(Mitigated, 1)
	tot.Add(EdgeError, 1)
	b, _ := json.Marshal(tot)
	if string(b) != `{"ok":2,"client_error":0,"server_error":0,"edge_error":1,"mitigated":1}` {
		t.Fatal(string(b))
	}
	if sum := tot.Plus(Totals{ServerError: 3}); sum.Total() != 7 || sum.Errors() != 4 || tot.Total() != 4 {
		t.Fatalf("%+v", sum)
	}
}

func TestEventCarriesRequestTimeInMillis(t *testing.T) {
	t.Parallel()
	e, ok := rec(t, `{"ClientLatitude":51.5,"ClientLongitude":-0.12,"EdgeStartTimestamp":1791946966123456789}`).Event("x", time.Unix(0, 1791946966123456789))
	if !ok || e.T != 1791946966123 {
		t.Fatalf("%+v %v", e, ok)
	}
}

func TestEventClampsImplausibleTime(t *testing.T) {
	t.Parallel()
	at := time.Unix(1791946966, 0)
	for ts, want := range map[time.Time]int64{
		at.Add(-9 * time.Minute):  at.Add(-9 * time.Minute).UnixMilli(),
		at.Add(30 * time.Second):  at.Add(30 * time.Second).UnixMilli(),
		at.Add(-11 * time.Minute): 0,
		at.Add(2 * time.Minute):   0,
		time.Unix(0, 0):           0,
	} {
		r := rec(t, "")
		r.EdgeStartTimestamp = Nanos(ts.UnixNano())
		if e, _ := r.Event("x", at); e.T != want {
			t.Errorf("%v: T %d, want %d", ts, e.T, want)
		}
	}
}

func TestNormPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"?a=1", "/"},
		{"/v3/chats?token=abc123&phone=+15551234567", "/v3/chats"},
		{"/v3/chats#frag", "/v3/chats"},
		{"//v3///chats/", "/v3/chats"},
		{"/v3/chats/12345/messages", "/v3/chats/:id/messages"},
		{"/v3/chats/0/messages", "/v3/chats/:id/messages"},
		{"/v3/chats/3f2504e0-4f89-11d3-9a0c-0305e82c3301", "/v3/chats/:id"},
		{"/v3/chats/3F2504E0-4F89-11D3-9A0C-0305E82C3301", "/v3/chats/:id"},
		{"/x/abcdefab-cdef-abcd-efab-cdefabcdefab", "/x/:id"},
		{"/x/abcdefabc-def-abcd-efab-cdefabcdefab", "/x/abcdefabc-def-abcd-efab-cdefabcdefab"}, // dash misplaced
		{"/blobs/deadbeefcafebabe", "/blobs/:id"},
		{"/blobs/0123456789abcdef0123", "/blobs/:id"},
		{"/blobs/deadbeefcafe", "/blobs/deadbeefcafe"}, // short hex is a word
		{"/phone/+15551234567/lines", "/phone/:id/lines"},
		{"/phone/%2B15551234567", "/phone/:id"},
		{"/phone/5551234567", "/phone/:id"},
		{"/v1/customers/555-123-4567/orders", "/v1/customers/:id/orders"},
		{"/v1/customers/555.123.4567", "/v1/customers/:id"},
		{"/v1/customers/(555)%20123-4567", "/v1/customers/:id"},
		{"/v1/customers/+44%207911%20123456", "/v1/customers/:id"},
		{"/v1/lookup/tel:+15551234567", "/v1/lookup/:id"},
		{"/v1/ssn/123-45-6789", "/v1/ssn/:id"},
		{"/v1/cards/4111-1111-1111-1111", "/v1/cards/:id"},
		{"/v1/cards/4111111111111111", "/v1/cards/:id"},
		{"/v2/reports/2026-12-06", "/v2/reports/:id"},    // 8 digits: a date is masked too, which only coarsens the endpoint
		{"/v1/users/john.smith", "/v1/users/john.smith"}, // a name cannot be told from a slug, so it passes
		{"/v1/oauth2/token", "/v1/oauth2/token"},
		{"/t/eyJhbGciOiJIUzI1NiJ9xYz", "/t/:id"},
		{"/t/aB3dE5fG7hI9jK1lM3nO5pQ7", "/t/:id"},
		{"/users/someone@example.com", "/users/:id"},
		{"/users/someone%40example.com", "/users/:id"},
		{"/v1/webhook-subscriptions", "/v1/webhook-subscriptions"},
		{"/a/b/c/d/e/f/g/h", "/a/b/c/d/e/f/..."},
		{"/" + strings.Repeat("abcdefghij-", 10), "/" + strings.Repeat("abcdefghij-", 10)[:79]},
		{"/café/x", "/café/x"},
	} {
		got := normPath(c.in)
		if got != c.want {
			t.Errorf("normPath(%q) = %q, want %q", c.in, got, c.want)
		}
		if len(got) > maxPathLen {
			t.Errorf("normPath(%q) longer than %d", c.in, maxPathLen)
		}
	}
}

func TestEndpoint(t *testing.T) {
	t.Parallel()
	for js, want := range map[string]string{
		`{}`: "",
		`{"ClientRequestMethod":"POST","ClientRequestPath":"/v3/chats/42?x=1"}`: "POST /v3/chats/:id",
		`{"ClientRequestPath":"/v3"}`:                                           "OTHER /v3",
		`{"ClientRequestMethod":"get<script>","ClientRequestPath":"/"}`:         "OTHER /",
		`{"ClientRequestMethod":"DELETE"}`:                                      "DELETE /",
	} {
		if got := rec(t, js).Endpoint(); got != want {
			t.Errorf("%s: Endpoint() = %q, want %q", js, got, want)
		}
	}
	// The raw path never reaches browsers.
	e, _ := rec(t, `{"ClientRequestMethod":"GET","ClientRequestPath":"/v3/secret-path"}`).Event("partner", t0)
	if b, _ := json.Marshal(e); bytes.Contains(b, []byte("secret")) {
		t.Fatalf("path leaked into the live event: %s", b)
	}
}

func TestTimestampAcceptsInstantLogsRFC3339(t *testing.T) {
	t.Parallel()
	e, ok := rec(t, `{"ClientLatitude":51.5,"ClientLongitude":-0.12,"EdgeStartTimestamp":"2026-10-14T15:06:07Z"}`).Event("x", time.Unix(1791990370, 0))
	want := int64(1791990367000)
	if !ok || e.T != want {
		t.Fatalf("%+v %v want %d", e, ok, want)
	}
	if r := rec(t, `{"EdgeStartTimestamp":"junk"}`); r.EdgeStartTimestamp != 0 {
		t.Fatal(r.EdgeStartTimestamp)
	}
}

func TestColoRejectsJunk(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"ATL": "ATL", "FRA1": "FRA1", "": "", "A": "", "atl": "", "ATL<x>": "", strings.Repeat("A", 1000): ""} {
		if got := ValidColo(in); got != want {
			t.Errorf("Colo(%.10q) = %q, want %q", in, got, want)
		}
	}
}

func TestNanos(t *testing.T) {
	t.Parallel()
	const ns = Nanos(1791990367123000000) // 2026-10-14T15:06:07.123Z
	for in, want := range map[string]Nanos{
		`"2026-10-14T15:06:07.123Z"`: ns, `1791990367123000000`: ns, `1791990367123000`: ns, `1791990367123`: ns,
		`1791990367.123`: ns, `"yesterday"`: 0, `null`: 0, `-5`: 0, `"1970-01-01T00:00:00Z"`: 0, `1e300`: 0,
		`1e10`: 0, `1e13`: 0, `1e16`: 0, // s, ms and us past int64 nanoseconds
	} {
		var n Nanos
		err := json.Unmarshal([]byte(in), &n)
		if err != nil || (n == 0) != (want == 0) || n-want > 1000 || want-n > 1000 { // float s to the microsecond
			t.Errorf("%s: %d %v, want %d", in, n, err, want)
		}
	}
}
