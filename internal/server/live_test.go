package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/metrics"
	"github.com/linq-team/specter/internal/summary"
	"github.com/linq-team/specter/internal/testutil"
)

// While Instant Logs is fresh, Logpush still counts but only Live reaches viewers.
func TestLiveMutesLogpushArcs(t *testing.T) {
	t.Parallel()
	h, cnt := hub.New(10, 5, time.Hour, hub.Identity("", false)), &metrics.Counters{}
	live := NewLive(h, cnt, testCfg.API)
	srv := httptest.NewServer(handler(h, fstest.MapFS{}, cnt, summary.New(1000, 1000), live))
	t.Cleanup(srv.Close)
	c, ctx := viewer(t, srv, h)

	var rec event.Record
	if err := json.Unmarshal([]byte(line(fmt.Sprintf(`,"EdgeStartTimestamp":%d`, time.Now().UnixNano()))), &rec); err != nil {
		t.Fatal(err)
	}
	live.Add(rec, 3)
	var old event.Record
	json.Unmarshal([]byte(line(`,"EdgeStartTimestamp":1`)), &old)
	live.Add(old, 1) // a straggler: dropped
	if cnt.LiveRecords.Load() != 1 || cnt.LiveLate.Load() != 1 {
		t.Fatalf("drawn %d late %d", cnt.LiveRecords.Load(), cnt.LiveLate.Load())
	}
	if code := post(t, srv, "/ingest", testutil.Gzip(line(fmt.Sprintf(`,"EdgeStartTimestamp":%d`, time.Now().Add(-time.Second).UnixNano())))); code != 204 {
		t.Fatalf("code %d", code)
	}
	if cnt.Batches.Load("logpush") != 1 {
		t.Fatal("logpush batch not counted")
	}
	if lag := cnt.LogpushLagMs.Load(); lag < 1000 || lag > 60000 {
		t.Fatalf("logpush lag %d", lag)
	}
	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go live.Run(rctx)
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var b event.Batch
	if err := json.Unmarshal(msg, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Events) != 1 || b.Totals != (event.Totals{OK: 3}) || !b.Live {
		t.Fatalf("first message should be the live batch, got %+v", b)
	}
	if (*Live)(nil).Fresh() {
		t.Fatal("nil Live must not be fresh")
	}
}

// Instant Logs replaces only Logpush: generic and OTLP batches still draw arcs and leave the Logpush lag alone.
func TestLiveDrawsGenericArcs(t *testing.T) {
	t.Parallel()
	h, cnt := hub.New(10, 5, time.Hour, hub.Identity("", false)), &metrics.Counters{}
	live := NewLive(h, cnt, testCfg.API)
	srv := httptest.NewServer(handler(h, fstest.MapFS{}, cnt, summary.New(1000, 1000), live))
	t.Cleanup(srv.Close)
	c, ctx := viewer(t, srv, h)

	var rec event.Record
	if err := json.Unmarshal([]byte(line(fmt.Sprintf(`,"EdgeStartTimestamp":%d`, time.Now().UnixNano()))), &rec); err != nil {
		t.Fatal(err)
	}
	live.Add(rec, 1)
	if !live.Fresh() {
		t.Fatal("live should be fresh")
	}
	body := fmt.Sprintf(`{"ts":%d,"host":"api.example.com","status":200,"lat":51.5,"lon":-0.12}`, time.Now().UnixMilli())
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
	if b.Live || len(b.Events) != 1 {
		t.Fatalf("first message should be the generic batch, got %+v", b)
	}
	if res, _ := postOTLP(t, srv, "application/json", "", otlpBody(status(200))); res.StatusCode != 200 {
		t.Fatalf("otlp code %d", res.StatusCode)
	}
	if _, msg, err = c.Read(ctx); err != nil || json.Unmarshal(msg, &b) != nil || b.Live || len(b.Events) != 1 {
		t.Fatalf("next message should be the OTLP batch, got %s %v", msg, err)
	}
	if lag := cnt.LogpushLagMs.Load(); lag != 0 {
		t.Fatalf("generic or OTLP batch set logpush lag %d", lag)
	}
}
