package instantlogs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/linq-team/specter/internal/event"
)

func testSource(api string) source {
	return source{api: api, token: "tok", zone: "z1", client: &http.Client{Timeout: 5 * time.Second}, lifetime: time.Hour}
}

func TestStreamCreatesSessionAndParses(t *testing.T) {
	t.Parallel()
	var body map[string]any
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/zones/z1/logpush/edge/jobs" {
				http.Error(w, "bad", 400)
				return
			}
			json.NewDecoder(r.Body).Decode(&body)
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"destination_conf": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"}})
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.Write(r.Context(), websocket.MessageText, []byte(
			`{"ClientRequestHost":"api.example.com","EdgeStartTimestamp":"2026-10-14T15:06:07Z","EdgeResponseStatus":200}`+"\n"+
				"junk\n"+`{"ClientRequestHost":"partner.example.com","EdgeResponseStatus":503,"sampleInterval":1000000000}`+"\n"+
				`{"ClientRequestHost":"api.example.com","EdgeResponseStatus":200,"sampleInterval":5000}`+"\n"))
		<-r.Context().Done()
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.hosts = []string{"api.example.com"}

	var mu sync.Mutex
	var got []event.Record
	var weights []int
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go src.stream(ctx, func(r event.Record, w int) {
		mu.Lock()
		defer mu.Unlock()
		got, weights = append(got, r), append(weights, w)
		if len(got) == 3 {
			cancel()
		}
	})
	<-ctx.Done()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || weights[0] != 1 || weights[1] != maxWeight || weights[2] != 5000 || got[1].EdgeResponseStatus != 503 {
		t.Fatalf("got %+v weights %v", got, weights)
	}
	sec := int64(1791990367) * 1e9
	if ts := int64(got[0].EdgeStartTimestamp); ts < sec || ts >= sec+1e9 {
		t.Fatalf("timestamp %d not spread within its second", ts)
	}
	if body["kind"] != "instant-logs" || !strings.Contains(body["filter"].(string), "api.example.com") {
		t.Fatalf("create body %v", body)
	}
}

func TestCreateTimesOut(t *testing.T) {
	t.Parallel()
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	defer srv.Close()
	defer close(hang)
	src := testSource(srv.URL)
	src.client = &http.Client{Timeout: 50 * time.Millisecond}
	done := make(chan error, 1)
	go func() { _, err := src.create(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want a timeout error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("create hung on a silent API")
	}
}

func TestSessionRotatesBeforeHourlyLimit(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"destination_conf": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"}})
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		<-r.Context().Done() // silent, like Cloudflare at the hour
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.lifetime = 200 * time.Millisecond

	start := time.Now()
	_ = src.session(context.Background(), func(event.Record, int) {})
	if d := time.Since(start); d > time.Second { // without the lifetime it waits the 2-minute idle
		t.Fatalf("silent session held %v", d)
	}
}

// The session URL opens the zone's raw log stream on its own, so a failed dial must not log it.
func TestDialErrorHidesSessionURL(t *testing.T) {
	t.Parallel()
	for _, dest := range []string{
		"wss://127.0.0.1:1/instant-logs/ws/sessions/SESSIONSECRET", // refused
		"ws://%zz/instant-logs/ws/sessions/SESSIONSECRET",          // unparsable
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"destination_conf": dest}})
		}))
		err := testSource(srv.URL).session(context.Background(), func(event.Record, int) {})
		srv.Close()
		if err == nil || !strings.HasPrefix(err.Error(), "dial: ") || strings.Contains(err.Error(), "SESSIONSECRET") {
			t.Errorf("%s: %v", dest, err)
		}
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Failures back off from 5s, doubling to 5 minutes; a session that lasted past the idle timeout
// opened fine, so the next one starts at once and the backoff starts over.
func TestStreamBacksOffAndResets(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var starts []time.Time
		src := testSource("http://api.invalid")
		src.client = &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
			starts = append(starts, time.Now())
			switch len(starts) {
			case 9:
				time.Sleep(idle + time.Minute) // a session that ran a while, then ended
			case 11:
				cancel()
			}
			return nil, errors.New("down")
		})}
		src.stream(ctx, func(event.Record, int) {})
		var gaps []time.Duration
		for i := 1; i < len(starts); i++ {
			gaps = append(gaps, starts[i].Sub(starts[i-1]))
		}
		s := time.Second
		if want := []time.Duration{5 * s, 10 * s, 20 * s, 40 * s, 80 * s, 160 * s, 300 * s, 300 * s, idle + time.Minute, 5 * s}; !slices.Equal(gaps, want) {
			t.Fatalf("gaps %v, want %v", gaps, want)
		}
	})
}
