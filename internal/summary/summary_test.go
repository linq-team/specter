package summary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/linq-team/specter/internal/event"
)

var t0 = time.Date(2026, 10, 13, 12, 0, 30, 0, time.UTC)

// r builds a located record at (lat, lon) with the given colo, asn and edge/origin status.
func r(lat, lon float64, colo string, asn int64, edge, origin int) event.Record {
	return event.Record{
		ClientLatitude: event.Coord(lat), ClientLongitude: event.Coord(lon),
		EdgeColoCode: colo, ClientASN: asn, EdgeResponseStatus: edge, OriginResponseStatus: origin,
	}
}

func add(s *Store, api string, rec event.Record, now time.Time) {
	e, located := rec.Event(api, now)
	s.Add(rec, e, located, now)
}

func addN(s *Store, n int, api string, rec event.Record, now time.Time) {
	for range n {
		add(s, api, rec, now)
	}
}

func f64(f float64) *float64 { return &f }

func TestTotalsOutcomesStatuses(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	addN(s, 3, "partner", r(39.74, -104.91, "ATL", 1, 200, 200), t0)
	addN(s, 2, "partner", r(39.74, -104.91, "ATL", 1, 502, 0), t0)                             // edge error
	addN(s, 1, "payments", r(40, -74, "EWR", 2, 503, 503), t0)                                 // server error
	addN(s, 1, "payments", r(40, -74, "EWR", 2, 404, 404), t0)                                 // client error
	addN(s, 1, "messages", event.Record{SecurityAction: "block", EdgeResponseStatus: 403}, t0) // no location
	q := s.query(Filter{}, 15, t0)
	if q.Total != 8 {
		t.Fatalf("total %d", q.Total)
	}
	if q.ByOutcome != (event.Totals{OK: 3, EdgeError: 2, ServerError: 1, ClientError: 1, Mitigated: 1}) {
		t.Fatalf("outcomes %+v", q.ByOutcome)
	}
	want := map[string]int{"200": 3, "502": 2, "503": 1, "404": 1, "403": 1}
	if fmt.Sprint(q.Statuses) != fmt.Sprint(want) {
		t.Fatalf("statuses %v", q.Statuses)
	}
	if len(q.Cities) != 2 || q.Cities[0].Lat != 39.7 || q.Cities[0].Lon != -104.9 || q.Cities[0].Total != 5 || q.Cities[0].Errors != 2 {
		t.Fatalf("cities %+v", q.Cities)
	}
	if q.APIs[0].API != "partner" || q.APIs[0].Errors != 2 || q.APIs[0].ByOutcome.OK != 3 {
		t.Fatalf("apis %+v", q.APIs)
	}
	pm := q.PerMinute[14].ByAPI
	if len(pm) != 3 || pm["partner"] != (event.Totals{OK: 3, EdgeError: 2}) || pm["payments"] != (event.Totals{ServerError: 1, ClientError: 1}) ||
		pm["messages"] != (event.Totals{Mitigated: 1}) || q.PerMinute[13].ByAPI != nil {
		t.Fatalf("per_minute by_api %+v / %+v", pm, q.PerMinute[13])
	}
	if q.AsOf != t0.UnixMilli() || q.WindowMinutes != 15 {
		t.Fatalf("as_of %d window %d", q.AsOf, q.WindowMinutes)
	}
}

func TestBucketsRotateAndExpire(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	rec := r(1, 1, "DEN", 1, 200, 200)
	addN(s, 1, "partner", rec, t0.Add(-40*time.Minute)) // too old to ever show
	addN(s, 2, "partner", rec, t0.Add(-20*time.Minute))
	addN(s, 3, "partner", rec, t0.Add(-5*time.Minute))
	addN(s, 4, "partner", rec, t0)
	if q := s.query(Filter{}, 30, t0); q.Total != 9 || len(q.PerMinute) != 30 {
		t.Fatalf("30m total %d minutes %d", q.Total, len(q.PerMinute))
	}
	q := s.query(Filter{}, 15, t0)
	if q.Total != 7 || len(q.PerMinute) != 15 {
		t.Fatalf("15m total %d minutes %d", q.Total, len(q.PerMinute))
	}
	last, first := q.PerMinute[14], q.PerMinute[0]
	if last.T != t0.Truncate(time.Minute).UnixMilli() || last.Total != 4 || first.T != last.T-14*60000 {
		t.Fatalf("per_minute %+v", q.PerMinute)
	}
	if q.PerMinute[9].Total != 3 { // 5 minutes before the newest
		t.Fatalf("per_minute %+v", q.PerMinute)
	}
	// 31 minutes later everything has aged out, and old buckets are dropped.
	later := t0.Add(31 * time.Minute)
	add(s, "partner", rec, later)
	if q := s.query(Filter{}, 30, later); q.Total != 1 {
		t.Fatalf("after expiry total %d", q.Total)
	}
	if n := len(s.byMinute); n != 1 {
		t.Fatalf("kept %d buckets", n)
	}
}

func TestMinuteFromEdgeTimestamp(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	rec := r(1, 1, "DEN", 1, 200, 200)
	rec.EdgeStartTimestamp = event.Nanos(t0.Add(-3 * time.Minute).UnixNano())
	add(s, "partner", rec, t0)
	rec.EdgeStartTimestamp = event.Nanos(t0.Add(-2 * time.Hour).UnixNano()) // insane: use receive time
	add(s, "partner", rec, t0)
	rec.EdgeStartTimestamp = event.Nanos(t0.Add(time.Hour).UnixNano()) // insane: use receive time
	add(s, "partner", rec, t0)
	q := s.query(Filter{}, 5, t0)
	if q.PerMinute[1].Total != 1 || q.PerMinute[4].Total != 2 {
		t.Fatalf("per_minute %+v", q.PerMinute)
	}
}

func TestFilters(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	addN(s, 1, "partner", r(39.7, -104.9, "DEN", 7922, 200, 200), t0)
	addN(s, 2, "partner", r(39.7, -104.9, "ATL", 7922, 200, 200), t0)
	addN(s, 4, "payments", r(39.7, -104.9, "DEN", 13335, 200, 200), t0)
	addN(s, 8, "partner", r(40.7, -74, "DEN", 13335, 200, 200), t0)
	cases := []struct {
		f    Filter
		want int
	}{
		{Filter{}, 15},
		{Filter{API: "partner"}, 11},
		{Filter{Colo: "DEN"}, 13},
		{Filter{ASN: 13335}, 12},
		{Filter{Lat: f64(39.7), Lon: f64(-104.9)}, 7},
		{Filter{API: "partner", Colo: "DEN"}, 9},
		{Filter{API: "partner", Colo: "DEN", ASN: 7922, Lat: f64(39.7), Lon: f64(-104.9)}, 1},
		{Filter{API: "messages"}, 0},
	}
	for _, c := range cases {
		if q := s.query(c.f, 15, t0); q.Total != c.want {
			t.Errorf("%+v: total %d, want %d", c.f, q.Total, c.want)
		}
	}
	q := s.query(Filter{Colo: "DEN", Lat: f64(39.7), Lon: f64(-104.9)}, 15, t0)
	b, _ := json.Marshal(q.Filter)
	if string(b) != `{"api":"","colo":"DEN","asn":0,"lat":39.7,"lon":-104.9}` {
		t.Fatalf("filter echo %s", b)
	}
	b, _ = json.Marshal(s.query(Filter{}, 15, t0).Filter)
	if string(b) != `{"api":"","colo":"","asn":0,"lat":null,"lon":null}` {
		t.Fatalf("empty filter echo %s", b)
	}
}

func TestTopListsOrderedAndCapped(t *testing.T) {
	t.Parallel()
	s := New(10000, 10000)
	for i := range 30 {
		colo := fmt.Sprintf("C%02d", i)
		addN(s, i+1, "partner", r(float64(i), 10, colo, int64(1000+i), 200, 200), t0)
		addN(s, 60, "partner", r(float64(i)+0.5, 20, colo, int64(1000+i), 200, 200), t0) // many cities
	}
	for i := range 60 {
		addN(s, 1, "partner", r(-float64(i), -20, "ZZZ", 1, 200, 200), t0)
	}
	q := s.query(Filter{}, 15, t0)
	if len(q.Colos) != 20 || q.Colos[0].Colo != "C29" || q.Colos[0].Total != 90 || q.Colos[19].Colo != "C10" {
		t.Fatalf("colos %+v", q.Colos)
	}
	if len(q.ASNs) != 20 || q.ASNs[0].ASN != 1029 {
		t.Fatalf("asns %+v", q.ASNs)
	}
	if len(q.Cities) != 50 {
		t.Fatalf("cities %d", len(q.Cities))
	}
	for i := 1; i < len(q.Cities); i++ {
		if q.Cities[i].Total > q.Cities[i-1].Total {
			t.Fatalf("cities not sorted: %+v", q.Cities)
		}
	}
}

func TestHotRoutes(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	hot := r(39.7, -104.9, "DEN", 7922, 522, 0)
	addN(s, 1900, "partner", hot, t0)
	hot.EdgeResponseStatus = 504
	addN(s, 20, "partner", hot, t0)
	addN(s, 480, "partner", r(39.7, -104.9, "DEN", 7922, 200, 200), t0)
	addN(s, 19, "partner", r(10, 10, "AMS", 3, 502, 502), t0)  // too few requests
	addN(s, 10, "payments", r(20, 20, "LHR", 4, 500, 500), t0) // 10/50 = 0.2, exactly the threshold
	addN(s, 40, "payments", r(20, 20, "LHR", 4, 200, 200), t0)
	addN(s, 9, "messages", r(30, 30, "CDG", 5, 500, 500), t0) // 9/50 just under
	addN(s, 41, "messages", r(30, 30, "CDG", 5, 200, 200), t0)
	addN(s, 100, "messages", r(40, 40, "SIN", 6, 404, 404), t0) // 4xx is not an error
	q := s.query(Filter{}, 15, t0)
	if len(q.HotRoutes) != 2 {
		t.Fatalf("hot %+v", q.HotRoutes)
	}
	h := q.HotRoutes[0]
	if h.API != "partner" || *h.Lat != 39.7 || *h.Lon != -104.9 || h.Colo != "DEN" || h.ASN != 7922 ||
		h.Name != "COMCAST-7922" || h.Total != 2400 || h.Errors != 1920 || h.ErrorRate != 0.8 || h.ByOutcome.EdgeError != 1920 {
		t.Fatalf("hot[0] %+v", h)
	}
	b, _ := json.Marshal(h.TopStatuses)
	if string(b) != `[["522",1900],["200",480],["504",20]]` {
		t.Fatalf("top statuses %s", b)
	}
	if q.HotRoutes[1].API != "payments" || q.HotRoutes[1].ErrorRate != 0.2 {
		t.Fatalf("hot[1] %+v", q.HotRoutes[1])
	}
	// More than 15 qualify: keep the 15 with the most errors.
	for i := range 20 {
		addN(s, 20+i, "partner", r(-50, float64(i), "SYD", 7, 502, 0), t0.Add(time.Second))
	}
	q = s.query(Filter{API: "partner"}, 15, t0.Add(time.Second))
	if len(q.HotRoutes) != 15 || q.HotRoutes[0].Errors != 1920 || q.HotRoutes[14].Errors != 26 {
		t.Fatalf("hot top 15: %d first %d last %d", len(q.HotRoutes), q.HotRoutes[0].Errors, q.HotRoutes[14].Errors)
	}
}

// rp is r with a request method and raw path.
func rp(rec event.Record, method, path string) event.Record {
	rec.ClientRequestMethod, rec.ClientRequestPath = method, path
	return rec
}

func TestHotRouteTopPaths(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	at := func(edge, origin int) event.Record { return r(39.7, -104.9, "DEN", 7922, edge, origin) }
	addN(s, 30, "api", rp(at(500, 500), "POST", "/v1/messages/12345?to=+15551234567"), t0)
	addN(s, 10, "api", rp(at(500, 500), "POST", "/v1/messages/67890"), t0.Add(-5*time.Minute))
	addN(s, 5, "api", rp(at(200, 200), "POST", "/v1/messages/1"), t0)
	addN(s, 8, "api", rp(at(502, 0), "GET", "/v1/chats"), t0)
	addN(s, 20, "api", rp(at(200, 200), "GET", "/v1/health"), t0)
	for i := range 6 { // more than topHotPaths, one error each
		addN(s, 1, "api", rp(at(503, 503), "GET", fmt.Sprintf("/v1/p%d", i)), t0)
	}
	addN(s, 50, "api", at(500, 500), t0)                                          // no path fields: not tracked
	addN(s, 30, "partner", rp(r(10, 10, "LHR", 1, 500, 500), "GET", "/v3/x"), t0) // another route
	q := s.query(Filter{}, 15, t0)
	if len(q.HotRoutes) != 2 || q.Paths != nil {
		t.Fatalf("hot %d, unfiltered paths %+v", len(q.HotRoutes), q.Paths)
	}
	got := q.HotRoutes[0].TopPaths
	b, _ := json.Marshal(got)
	if len(got) != topHotPaths || got[0].Path != "POST /v1/messages/:id" || got[0].Total != 45 || got[0].Errors != 40 ||
		got[0].Statuses["500"] != 40 || got[0].Statuses["200"] != 5 || got[1].Path != "GET /v1/chats" || got[1].Errors != 8 ||
		got[2].Path != "GET /v1/p0" || strings.Contains(string(b), "15551234567") || strings.Contains(string(b), "12345") {
		t.Fatalf("top paths %s", b)
	}
	// A filter adds a filter-level list that also holds routes too small to be hot.
	q = s.query(Filter{API: "api"}, 15, t0)
	if len(q.Paths) != 9 || q.Paths[0].Path != "POST /v1/messages/:id" || q.Paths[len(q.Paths)-1].Path != "GET /v1/health" {
		t.Fatalf("filter paths %+v", q.Paths)
	}
	// One minute only drops the 5-minute-old batch.
	if q = s.query(Filter{}, 1, t0); q.HotRoutes[0].TopPaths[0].Total != 35 {
		t.Fatalf("1-minute paths %+v", q.HotRoutes[0].TopPaths)
	}
}

func TestPathCaps(t *testing.T) {
	t.Parallel()
	s := New(10000, 10000)
	rec := r(1, 1, "DEN", 1, 500, 500)
	for i := range 2 * maxRoutePaths {
		add(s, "api", rp(rec, "GET", fmt.Sprintf("/p%d", i)), t0)
	}
	b := s.byMinute[t0.Unix()/60]
	c := b.routes[route{api: "api", lat: 10, lon: 10, colo: "DEN", asn: 1}]
	if len(c.paths) != maxRoutePaths || c.paths[maxRoutePaths-1].ep != other || c.paths[maxRoutePaths-1].total != maxRoutePaths+1 {
		t.Fatalf("route cap: %d paths, last %+v", len(c.paths), c.paths[len(c.paths)-1])
	}
	// The per-minute budget stops new entries; existing "other" buckets still count.
	for i := 0; b.paths < pathBudget; i++ {
		add(s, "api", rp(r(float64(i%900)/10, 2+float64(i/900), "DEN", 1, 500, 500), "GET", "/x"), t0)
	}
	add(s, "api", rp(r(-1, -1, "LHR", 2, 500, 500), "GET", "/new"), t0)
	add(s, "api", rp(rec, "GET", "/new"), t0)
	if b.paths != pathBudget || b.routes[route{api: "api", lat: -10, lon: -10, colo: "LHR", asn: 2}].paths != nil ||
		c.paths[maxRoutePaths-1].total != maxRoutePaths+2 {
		t.Fatalf("budget: %d entries", b.paths)
	}
	if q := s.query(Filter{}, 15, t0); q.Total != 2*maxRoutePaths+pathBudget-maxRoutePaths+2 {
		t.Fatalf("totals must stay exact: %d", q.Total)
	}
}

func TestRouteCapsKeepTotals(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	for i := range 25 {
		add(s, "partner", r(float64(i), 1, "DEN", 1, 502, 0), t0.Add(-time.Duration(i%3)*time.Minute))
	}
	q := s.query(Filter{}, 15, t0)
	if q.Total != 25 || q.ByOutcome.EdgeError != 25 || q.Statuses["502"] != 25 || q.APIs[0].Total != 25 {
		t.Fatalf("overflowed records must still count: total %d %+v", q.Total, q.ByOutcome)
	}
	if len(q.Cities) != 10 || s.routes > 10+3 { // the cap plus one fallback route per API per minute
		t.Fatalf("cities %d routes %d", len(q.Cities), s.routes)
	}
	// Expired minutes give their routes back.
	later := t0.Add(Window * time.Minute)
	add(s, "partner", r(89, 1, "DEN", 1, 200, 200), later)
	if q := s.query(Filter{}, 1, later); len(q.Cities) != 1 || s.routes != 1 {
		t.Fatalf("after expiry: cities %d routes %d", len(q.Cities), s.routes)
	}
}

// A burst minute hits the per-minute cap and leaves the global budget for later minutes.
func TestBurstMinuteCannotStarveTheWindow(t *testing.T) {
	t.Parallel()
	s := New(100, 10)
	for i := range 500 {
		add(s, "partner", r(float64(i%900)/10, 1, "DEN", 1, 200, 200), t0.Add(-time.Minute))
	}
	for i := range 10 {
		add(s, "partner", r(float64(i), 2, "DEN", 1, 200, 200), t0)
	}
	q := s.query(Filter{}, 1, t0)
	if len(q.Cities) != 10 || q.Total != 10 || s.routes != 10+1+10 {
		t.Fatalf("cities %d total %d routes %d", len(q.Cities), q.Total, s.routes)
	}
}

func TestStatusesFoldIntoOther(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	rec := r(1, 1, "DEN", 1, 0, 0)
	for code := 500; code < 520; code++ {
		rec.EdgeResponseStatus, rec.OriginResponseStatus = code, code
		rec.ClientRequestMethod, rec.ClientRequestPath = "GET", "/x"
		add(s, "partner", rec, t0)
	}
	q := s.query(Filter{API: "partner"}, 15, t0)
	if b, _ := json.Marshal(q.HotRoutes[0].TopStatuses); !strings.Contains(string(b), `["other",13]`) {
		t.Fatalf("top statuses %s", b) // the page reads "other" as a string key
	}
	if len(q.Statuses) != maxStatuses || q.Statuses[other] != 20-maxStatuses+1 || len(q.Paths[0].Statuses) != maxStatuses {
		t.Fatalf("statuses %v paths %+v", q.Statuses, q.Paths)
	}
}

func TestDefaultQueryCached(t *testing.T) {
	t.Parallel()
	s := New(1000, 1000)
	add(s, "partner", r(1, 1, "DEN", 1, 200, 200), t0)
	if s.query(Filter{}, 15, t0).Total != 1 {
		t.Fatal("first query")
	}
	add(s, "partner", r(1, 1, "DEN", 1, 200, 200), t0)
	if s.query(Filter{}, 15, t0.Add(4*time.Second)).Total != 1 {
		t.Fatal("default query should be cached for 5s")
	}
	if s.query(Filter{}, 14, t0.Add(4*time.Second)).Total != 2 {
		t.Fatal("other queries are not cached")
	}
	if s.query(Filter{}, 15, t0.Add(6*time.Second)).Total != 2 {
		t.Fatal("cache should expire")
	}
}

// Uncached queries take turns, each holding the next back for as long as it ran; the default one never waits.
func TestUncachedQueriesTakeTurns(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	add(s, "partner", r(1, 1, "DEN", 1, 200, 200), t0)
	filtered := func(wait time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		q, err := s.Query(ctx, Filter{API: "partner"}, 30, t0)
		if err == nil && q.Total != 1 {
			t.Fatalf("total %d", q.Total)
		}
		return err
	}
	s.mu.Lock() // a busy ingest: the first query takes at least this long
	time.AfterFunc(300*time.Millisecond, s.mu.Unlock)
	if err := filtered(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := filtered(50 * time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ran without waiting its turn: %v", err)
	}
	if q, err := s.Query(context.Background(), Filter{}, DefaultMinutes, t0); err != nil || q.Total != 1 {
		t.Fatalf("default query: %d %v", q.Total, err)
	}
	if err := filtered(5 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyListsSerializeAsArrays(t *testing.T) {
	t.Parallel()
	b, _ := json.Marshal(New(10, 10).query(Filter{}, 1, t0))
	for _, k := range []string{`"apis":[]`, `"colos":[]`, `"asns":[]`, `"cities":[]`, `"hot_routes":[]`, `"statuses":{}`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("missing %s in %s", k, b)
		}
	}
}

func TestASNName(t *testing.T) {
	t.Parallel()
	for asn, want := range map[int64]string{7922: "COMCAST-7922", 13335: "CLOUDFLARENET", 0: "", 4294967295: "", -1: ""} {
		if got := ASNName(asn); got != want {
			t.Errorf("ASNName(%d) = %q, want %q", asn, got, want)
		}
	}
	q := func() Response {
		s := New(10, 10)
		add(s, "partner", r(1, 1, "DEN", 13335, 200, 200), t0)
		return s.query(Filter{}, 15, t0)
	}()
	if q.ASNs[0].Name != "CLOUDFLARENET" {
		t.Fatalf("asns %+v", q.ASNs)
	}
}

func TestNaNLocationIsNotACity(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	add(s, "partner", event.Record{ClientLatitude: event.Coord(math.NaN()), EdgeResponseStatus: 200}, t0)
	if q := s.query(Filter{}, 15, t0); q.Total != 1 || len(q.Cities) != 0 {
		t.Fatalf("%+v", q)
	}
}

// BenchmarkQuery30x10k is a full window of 10k routes per minute, uncached.
func BenchmarkQuery30x10k(b *testing.B) {
	s := New(Window*10000, 10000)
	for m := range Window {
		at := t0.Add(-time.Duration(m) * time.Minute)
		for i := range 10000 {
			add(s, "partner", r(float64(i%900)/10, float64(i/900), "DEN", int64(i%500), 200+i%3*151, 0), at)
		}
	}
	b.ResetTimer()
	for range b.N {
		s.query(Filter{}, 30, t0)
	}
}

func TestQuerySinceIsStoreStart(t *testing.T) {
	t.Parallel()
	before := time.Now().UnixMilli()
	s := New(10, 10)
	if r := s.query(Filter{}, 5, time.Now()); r.Since < before || r.Since > time.Now().UnixMilli() {
		t.Fatalf("since = %d, want store start", r.Since)
	}
}

func TestQueryNowRunsOnAfterIngestStops(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	add(s, "partner", r(39.7, -104.9, "DEN", 7922, 200, 200), t0)
	later := t0.Add(5 * time.Minute)
	if res := s.query(Filter{}, 15, later); res.AsOf != t0.UnixMilli() || res.Now != later.UnixMilli() {
		t.Fatalf("as_of %d now %d, want %d and %d", res.AsOf, res.Now, t0.UnixMilli(), later.UnixMilli())
	}
}

func TestQueryClampsMinutes(t *testing.T) {
	t.Parallel()
	s := New(10, 10)
	for _, c := range []struct{ in, want int }{{1, 1}, {DefaultMinutes, DefaultMinutes}, {Window, Window}, {0, 1}, {-5, 1}, {Window + 1, Window}, {1 << 40, Window}} {
		if r := s.query(Filter{}, c.in, time.Now()); r.WindowMinutes != c.want || len(r.PerMinute) != c.want {
			t.Errorf("minutes %d: window %d with %d minutes, want %d", c.in, r.WindowMinutes, len(r.PerMinute), c.want)
		}
	}
}
