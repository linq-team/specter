package main

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/linq-team/specter/internal/config"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/metrics"
	"github.com/linq-team/specter/internal/server"
	"github.com/linq-team/specter/internal/summary"
	"github.com/linq-team/specter/internal/testutil"
)

// env is a getenv over vars, with a free loopback address and a valid config unless vars set them.
func env(t *testing.T, vars map[string]string) func(string) string {
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(`{"apis": [{"name": "web", "hosts": ["*"]}], "origin": {"lat": 1, "lon": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"SPECTER_ADDR": freeAddr(t), "SPECTER_CONFIG": cfg}
	maps.Copy(all, vars)
	return func(k string) string { return all[k] }
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestRunStartupPolicy(t *testing.T) {
	t.Parallel()
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"apis": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		vars    map[string]string
		wantErr string // "" means it starts
	}{
		"no token":                 {nil, "SPECTER_INGEST_TOKEN is unset"},
		"open ingest needs 1":      {map[string]string{"SPECTER_ALLOW_OPEN_INGEST": "true"}, "SPECTER_INGEST_TOKEN is unset"},
		"open ingest":              {map[string]string{"SPECTER_ALLOW_OPEN_INGEST": "1"}, ""},
		"token":                    {map[string]string{"SPECTER_INGEST_TOKEN": "t"}, ""},
		"two tokens":               {map[string]string{"SPECTER_INGEST_TOKEN": "t1, t2"}, ""},
		"only commas and spaces":   {map[string]string{"SPECTER_INGEST_TOKEN": " , ,", "SPECTER_ALLOW_OPEN_INGEST": "1"}, "SPECTER_INGEST_TOKEN holds no token"},
		"config set but missing":   {map[string]string{"SPECTER_INGEST_TOKEN": "t", "SPECTER_CONFIG": "/nonexistent/config.json"}, "SPECTER_CONFIG is set but unreadable"},
		"invalid config":           {map[string]string{"SPECTER_INGEST_TOKEN": "t", "SPECTER_CONFIG": bad}, "apis"},
		"half of instant logs":     {map[string]string{"SPECTER_INGEST_TOKEN": "t", "CLOUDFLARE_ZONE_ID": "z"}, ""},
		"both instant logs values": {map[string]string{"SPECTER_INGEST_TOKEN": "t", "CLOUDFLARE_ZONE_ID": "z", "CLOUDFLARE_INSTANT_LOGS_TOKEN": "x"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // a setup that passes starts and stops at once
			err := run(ctx, env(t, c.vars))
			if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("err %v, want %q", err, c.wantErr)
			}
		})
	}
}

// On SIGTERM viewers are told to reconnect (to another replica), and run returns only after that,
// since the process exits when it does and a viewer cut off without a close frame sees 1006.
func TestRunServesUntilCancelled(t *testing.T) {
	t.Parallel()
	getenv := env(t, map[string]string{"SPECTER_INGEST_TOKEN": "t"})
	base := "http://" + getenv("SPECTER_ADDR")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- run(ctx, getenv) }()
	client := &http.Client{Transport: &http.Transport{}}
	// Startup gzips the page's assets, which takes seconds under -race beside parallel tests.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("not serving: %v", err)
		}
	}
	resp, err := client.Post(base+"/ingest", "application/x-ndjson", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ingest without the token: %d", resp.StatusCode)
	}

	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	c, _, err := websocket.Dial(wctx, "ws"+strings.TrimPrefix(base, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	client.CloseIdleConnections() // Shutdown waits 5s for a dialed connection that never sent a request
	cancel()
	// The viewer is not reading yet, so its close handshake, and with it run, cannot finish.
	select {
	case err := <-errc:
		t.Fatalf("run returned (%v) before the viewer was closed", err)
	case <-time.After(500 * time.Millisecond):
	}
	for err == nil {
		_, _, err = c.Read(wctx)
	}
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("viewer got %v, want going away", err)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after cancel")
	}
}

// A client that never sends the body it declared is cut off, while a websocket outlives the same
// timeouts. The real timeouts are a minute; the test shortens them.
func TestServerTimeoutsSpareWebsockets(t *testing.T) {
	t.Parallel()
	h := hub.New(10, 5, time.Hour, hub.Identity("", false))
	srv := newServer("", server.Handler(server.Options{
		Hub: h, Static: fstest.MapFS{"index.html": {Data: []byte("x")}}, Counters: &metrics.Counters{},
		Summary: summary.New(10, 10), Config: config.Demo(), IngestToken: "t",
	}))
	if srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.ReadHeaderTimeout == 0 || srv.ErrorLog == nil {
		t.Fatalf("unbounded server: %+v", srv)
	}
	srv.ReadTimeout, srv.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	ts := httptest.NewUnstartedServer(nil)
	ts.Config = srv
	ts.Start()
	defer ts.Close()

	for _, req := range []string{
		"POST /ingest HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n", // unauthenticated
		"GET /healthz HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n",
	} {
		c, err := net.Dial("tcp", ts.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte(req))
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadAll(c); err != nil { // the server closes the connection; a client-side timeout fails
			t.Errorf("%q held open: %v", strings.SplitN(req, "\r\n", 2)[0], err)
		}
		c.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	testutil.WaitFor(t, func() bool { return h.Count() == 1 })
	time.Sleep(3 * srv.ReadTimeout)
	h.Publish([]byte(`{"x":1}`))
	if _, msg, err := ws.Read(ctx); err != nil || string(msg) != `{"x":1}` {
		t.Fatalf("websocket after the timeouts: %q %v", msg, err)
	}
}

func TestMemoryLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for content, want := range map[string]int64{
		"536870912\n": 483183819, // 512Mi
		"max\n":       0,
		"":            0,
		"-1":          0,
	} {
		p := filepath.Join(dir, "memory.max")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := memoryLimit(p); got != want {
			t.Errorf("%q: %d, want %d", content, got, want)
		}
	}
	if got := memoryLimit(filepath.Join(dir, "missing")); got != 0 {
		t.Errorf("no cgroup file: %d", got)
	}
}
