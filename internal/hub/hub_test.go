package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/linq-team/specter/internal/testutil"
)

// Tests key viewers by a header, as behind an auth proxy.
const identityHeader = "X-Viewer"

var byViewer = Identity(identityHeader, false)

func dial(t *testing.T, srv *httptest.Server, origin string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	opts := &websocket.DialOptions{HTTPHeader: http.Header{identityHeader: {"a@example.com"}}}
	if origin != "" {
		opts.HTTPHeader.Set("Origin", origin)
	}
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), opts)
	return c, err
}

func TestPublishReachesViewer(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	testutil.WaitFor(t, func() bool { return h.Count() == 1 })
	h.Publish([]byte(`{"x":1}`))
	_, msg, err := c.Read(context.Background())
	if err != nil || string(msg) != `{"x":1}` {
		t.Fatalf("%q %v", msg, err)
	}
	c.Close(websocket.StatusNormalClosure, "")
	testutil.WaitFor(t, func() bool { return h.Count() == 0 })
}

func TestIdleViewerGetsHeartbeat(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	h.pingEvery = 20 * time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	typ, msg, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(msg) != `{"hb":1}` {
		t.Fatalf("%v %q %v", typ, msg, err)
	}
}

func TestSlowViewerIsDroppedWithoutBlocking(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	c, _ := h.add("a@example.com")
	for i := 0; i < queueLen; i++ {
		h.Publish([]byte("m"))
	}
	if dropped := h.Publish([]byte("m")); dropped != 1 || h.Count() != 0 {
		t.Fatalf("dropped %d count %d", dropped, h.Count())
	}
	for i := 0; i < queueLen; i++ {
		<-c.send
	}
	if _, open := <-c.send; open {
		t.Fatal("dropped viewer's queue should be closed")
	}
}

func TestGlobalViewerCap(t *testing.T) {
	t.Parallel()
	h := New(1, 5, time.Hour, byViewer)
	h.add("a@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d", rec.Code)
	}
}

func TestPerPersonCap(t *testing.T) {
	t.Parallel()
	h := New(10, 1, time.Hour, byViewer)
	h.add("a@example.com")
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set(identityHeader, "a@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code %d", rec.Code)
	}
}

func TestPerPersonCapClosesWebsocketWithCode(t *testing.T) {
	t.Parallel()
	h := New(10, 1, time.Hour, byViewer)
	h.add("a@example.com")
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if _, _, err := c.Read(context.Background()); websocket.CloseStatus(err) != StatusTooManyTabs {
		t.Fatalf("close %v", err)
	}
	if h.Count() != 1 {
		t.Fatalf("count %d", h.Count())
	}
}

func TestDeflateNegotiatedAndOptional(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, mode := range []websocket.CompressionMode{websocket.CompressionNoContextTakeover, websocket.CompressionDisabled} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		opts := &websocket.DialOptions{CompressionMode: mode, HTTPHeader: http.Header{identityHeader: {"a@example.com"}}}
		c, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), opts)
		if err != nil {
			t.Fatal(err)
		}
		ext := res.Header.Get("Sec-WebSocket-Extensions")
		if got, want := strings.Contains(ext, "permessage-deflate"), mode != websocket.CompressionDisabled; got != want {
			t.Fatalf("mode %v: extensions %q", mode, ext)
		}
		testutil.WaitFor(t, func() bool { return h.Count() == 1 })
		big := []byte(`{"events":[` + strings.Repeat(`{"lat":1,"lon":2,"api":"partner"},`, 500) + `{}]}`)
		h.Publish(big)
		if _, msg, err := c.Read(ctx); err != nil || string(msg) != string(big) {
			t.Fatalf("mode %v: %d bytes %v", mode, len(msg), err)
		}
		c.Close(websocket.StatusNormalClosure, "")
		testutil.WaitFor(t, func() bool { return h.Count() == 0 })
		cancel()
	}
}

func TestRejectsForeignOrigin(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, o := range []string{"https://evil.example", "https://specter.example.com.evil.example"} {
		if _, err := dial(t, srv, o); err == nil {
			t.Fatalf("origin %s accepted", o)
		}
	}
	testutil.WaitFor(t, func() bool { return h.Count() == 0 })
}

func TestLifetimeEndsConnection(t *testing.T) {
	t.Parallel()
	h := New(10, 5, 100*time.Millisecond, byViewer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, _, err = c.Read(context.Background())
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("want normal closure, got %v", err)
	}
	testutil.WaitFor(t, func() bool { return h.Count() == 0 })
}

func TestCloseAll(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	testutil.WaitFor(t, func() bool { return h.Count() == 1 })
	h.CloseAll()
	// Until the viewer reads its close frame and replies, the handshake and so Wait are pending.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := h.Wait(ctx); err == nil {
		t.Fatal("Wait returned before the viewer was closed")
	}
	_, _, err = c.Read(context.Background())
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("want going away, got %v", err)
	}
	if err := h.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c, status := h.add("b@example.com"); c != nil || status != http.StatusServiceUnavailable {
		t.Fatal("closed hub accepted a viewer")
	}
}

func TestNewViewerGetsRecentBatchesThenLive(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	h.Publish([]byte(`{"n":1}`)) // nobody connected yet
	h.Publish([]byte(`{"n":2}`))
	h.mu.Lock()
	h.recent = append([]recentMsg{{at: time.Now().Add(-2 * replayWindow), msg: []byte(`{"n":0}`)}}, h.recent...) // too old to replay
	h.mu.Unlock()
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := dial(t, srv, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	testutil.WaitFor(t, func() bool { return h.Count() == 1 })
	h.Publish([]byte(`{"n":3}`))
	for _, want := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		_, msg, err := c.Read(context.Background())
		if err != nil || string(msg) != want {
			t.Fatalf("got %q %v, want %s", msg, err, want)
		}
	}
}

func TestReplayIsBounded(t *testing.T) {
	t.Parallel()
	h := New(10, 5, time.Hour, byViewer)
	for range maxReplay + 10 {
		h.Publish([]byte(`{}`))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.recent) != maxReplay {
		t.Fatalf("kept %d", len(h.recent))
	}
}

func TestAddReportsRejectStatus(t *testing.T) {
	t.Parallel()
	h := New(2, 1, time.Hour, byViewer)
	if c, status := h.add("a@example.com"); c == nil || status != 0 {
		t.Fatalf("first add: %v %d", c, status)
	}
	if _, status := h.add("a@example.com"); status != http.StatusTooManyRequests {
		t.Fatalf("per person: %d", status)
	}
	h.add("b@example.com")
	if _, status := h.add("c@example.com"); status != http.StatusServiceUnavailable {
		t.Fatalf("global: %d", status)
	}
}

func TestJitteredLifetime(t *testing.T) {
	t.Parallel()
	seen := map[time.Duration]bool{}
	for range 200 {
		d := jittered(time.Hour)
		if d < 54*time.Minute || d > 66*time.Minute {
			t.Fatalf("out of range: %v", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatal("no jitter")
	}
}

func TestIdentityFallsBackToClientIP(t *testing.T) {
	t.Parallel()
	req := func(hdr, xff string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r.RemoteAddr = "192.0.2.7:4321"
		if hdr != "" {
			r.Header.Set(identityHeader, hdr)
		}
		for line := range strings.SplitSeq(xff, "\n") {
			if line != "" {
				r.Header.Add("X-Forwarded-For", line)
			}
		}
		return r
	}
	for _, c := range []struct {
		header        string
		trust         bool
		hdr, xff, who string
	}{
		{identityHeader, false, "a@example.com", "198.51.100.1", "a@example.com"},
		{identityHeader, false, "", "198.51.100.1", "192.0.2.7"},         // XFF ignored unless trusted
		{identityHeader, true, "", "198.51.100.1, 10.0.0.1", "10.0.0.1"}, // last hop only
		{identityHeader, true, "", "203.0.113.9 ,198.51.100.1 ", "198.51.100.1"},
		{identityHeader, true, "", "198.51.100.1, ", "192.0.2.7"},        // empty last hop
		{identityHeader, true, "", "198.51.100.1, garbage", "192.0.2.7"}, // invalid last hop
		{identityHeader, true, "", "6.6.6.6\n10.0.0.9", "10.0.0.9"},      // a proxy that appends its own header line
		{identityHeader, true, "", "6.6.6.6, 7.7.7.7\n10.0.0.9, 10.0.0.1", "10.0.0.1"},
		{"", true, "a@example.com", "", "192.0.2.7"}, // no header configured, no XFF
		{"", false, "", "", "192.0.2.7"},
	} {
		if got := Identity(c.header, c.trust)(req(c.hdr, c.xff)); got != c.who {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}
