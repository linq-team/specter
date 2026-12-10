// Package summary keeps per-minute counts of every allowlisted record for the
// last 30 minutes and answers GET /api/summary from them.
package summary

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/linq-team/specter/internal/event"
)

const (
	// Window is how many minutes are kept, and the longest query.
	Window = 30
	// DefaultMinutes is the page's window, and the only query that is cached.
	DefaultMinutes = 15
	cacheFor       = 5 * time.Second
	noLoc          = math.MinInt16
	// maxStatuses bounds distinct status codes per route-minute and per endpoint, "other" included.
	maxStatuses = 8
	otherStatus = math.MaxUint16
	other       = "other"
)

// route is what one request is counted under. Lat/lon are tenths of a degree, noLoc when unknown.
type route struct {
	api      string
	lat, lon int16
	colo     string
	asn      int64
}

type stat struct {
	code uint16
	n    uint32
}

type counts struct {
	out   event.Totals
	st    []stat
	paths []pathStat
}

// pathStat counts one normalized "METHOD /path" (event.Record.Endpoint) on one route.
type pathStat struct {
	ep            string
	total, errors uint32
	st            []stat
}

const (
	maxRoutePaths = 50   // distinct endpoints per route-minute, "other" included
	pathBudget    = 5000 // endpoint entries per minute across all routes, bounds memory
)

type bucket struct {
	routes map[route]*counts
	paths  int // pathStat entries, at most pathBudget
}

// Store holds the counts. It is safe for concurrent use.
type Store struct {
	mu        sync.Mutex
	maxRoutes int               // across every minute
	perMinute int               // in any one minute, so a burst cannot starve the rest of the window
	routes    int               // across every minute
	byMinute  map[int64]*bucket // key: unix minute
	lastAdd   int64             // unix ms
	cached    *Response
	cachedAt  time.Time
	started   int64         // unix ms; minutes before this lost the records that arrived earlier
	turn      chan struct{} // held by the uncached query running, and for as long again after it
}

// New keeps at most maxRoutes distinct routes across the whole window and perMinute in any one
// minute. Records past either cap are counted under a location-less (api) route, so totals stay
// exact; those fallbacks add at most one route per API per minute on top of maxRoutes.
func New(maxRoutes, perMinute int) *Store {
	return &Store{
		maxRoutes: maxRoutes, perMinute: perMinute, byMinute: map[int64]*bucket{}, started: time.Now().UnixMilli(),
		turn: make(chan struct{}, 1),
	}
}

func minuteOf(t time.Time) int64 { return t.Unix() / 60 }

// tenths stores a coordinate in 2 bytes; degrees undoes it.
func tenths(f float64) int16  { return int16(math.Round(f * 10)) }
func degrees(t int16) float64 { return float64(t) / 10 }
func statusKey(code uint16) string {
	if code == otherStatus {
		return other
	}
	return strconv.Itoa(int(code))
}

// Add counts r, received at now. e and located are r.Event(api, now), passed in so each record is read once.
func (s *Store) Add(r event.Record, e event.Event, located bool, now time.Time) {
	k := route{api: e.API, lat: noLoc, lon: noLoc, colo: e.Colo, asn: e.ASN}
	if located {
		k.lat, k.lon = tenths(e.Lat), tenths(e.Lon)
	}
	nowMin := minuteOf(now)
	bm := nowMin // a missing or implausible request time counts at arrival
	if ts := r.EdgeStartTimestamp.Time(); !ts.Before(now.Add(-Window*time.Minute)) && !ts.After(now.Add(time.Minute)) {
		bm = min(minuteOf(ts), nowMin)
	}
	ep := r.Endpoint()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastAdd = max(s.lastAdd, now.UnixMilli())
	for m, b := range s.byMinute {
		if m <= nowMin-Window {
			s.routes -= len(b.routes)
			delete(s.byMinute, m)
		}
	}
	b := s.byMinute[bm]
	if b == nil {
		b = &bucket{routes: map[route]*counts{}}
		s.byMinute[bm] = b
	}
	c := b.routes[k]
	if c == nil && (s.routes >= s.maxRoutes || len(b.routes) >= s.perMinute) {
		k = route{api: e.API, lat: noLoc, lon: noLoc}
		c = b.routes[k]
	}
	if c == nil {
		c = &counts{}
		b.routes[k] = c
		s.routes++
	}
	c.out.Add(e.Outcome, 1)
	c.st = addStat(c.st, uint16(e.Status))
	if ep != "" {
		b.addPath(c, ep, uint16(e.Status), e.Outcome.IsError())
	}
}

// addStat counts code; past maxStatuses distinct codes it counts as otherStatus.
func addStat(st []stat, code uint16) []stat {
	if code == 0 {
		return st
	}
	find := func(code uint16) int { return slices.IndexFunc(st, func(s stat) bool { return s.code == code }) }
	i := find(code)
	if i < 0 && len(st) >= maxStatuses-1 {
		code, i = otherStatus, find(otherStatus)
	}
	if i < 0 {
		return append(st, stat{code, 1})
	}
	st[i].n++
	return st
}

// addPath counts ep on c. Past the per-route cap or the bucket budget it counts as
// "other"; past the budget with no "other" entry yet it is dropped (route totals stay exact).
func (b *bucket) addPath(c *counts, ep string, code uint16, isErr bool) {
	find := func(ep string) int { return slices.IndexFunc(c.paths, func(p pathStat) bool { return p.ep == ep }) }
	i := find(ep)
	if i < 0 && (len(c.paths) >= maxRoutePaths-1 || b.paths >= pathBudget) {
		ep, i = other, find(other)
	}
	if i < 0 {
		if b.paths >= pathBudget {
			return
		}
		c.paths = append(c.paths, pathStat{ep: ep})
		b.paths++
		i = len(c.paths) - 1
	}
	p := &c.paths[i]
	p.total++
	if isErr {
		p.errors++
	}
	p.st = addStat(p.st, code)
}

// Filter fields are ANDed; zero values match everything. Lat and Lon go together.
type Filter struct {
	API  string   `json:"api"`
	Colo string   `json:"colo"`
	ASN  int64    `json:"asn"`
	Lat  *float64 `json:"lat"`
	Lon  *float64 `json:"lon"`
}

func (f Filter) zero() bool { return f == Filter{} }

func (f Filter) match(k route) bool {
	return (f.API == "" || f.API == k.api) && (f.Colo == "" || f.Colo == k.colo) && (f.ASN == 0 || f.ASN == k.asn) &&
		(f.Lat == nil || tenths(*f.Lat) == k.lat && tenths(*f.Lon) == k.lon)
}

// Minute is one minute of the window, oldest first.
type Minute struct {
	T      int64                   `json:"t"`
	Total  int                     `json:"total"`
	Errors int                     `json:"errors"`
	ByAPI  map[string]event.Totals `json:"by_api,omitempty"` // the page's counters sum the APIs it shows
}

// API is one API's share of the window.
type API struct {
	API       string       `json:"api"`
	Total     int          `json:"total"`
	Errors    int          `json:"errors"`
	ByOutcome event.Totals `json:"by_outcome"`
}

// Colo is one edge location's share of the window.
type Colo struct {
	Colo   string `json:"colo"`
	Total  int    `json:"total"`
	Errors int    `json:"errors"`
}

// ASN is one client network's share of the window.
type ASN struct {
	ASN    int64  `json:"asn"`
	Name   string `json:"name"`
	Total  int    `json:"total"`
	Errors int    `json:"errors"`
}

// City is one 0.1 degree client location's share of the window.
type City struct {
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Total  int     `json:"total"`
	Errors int     `json:"errors"`
}

// HotRoute is an (API, location, edge, network) route with at least hotMinTotal requests
// and hotMinRate of them errors: where users are hurting.
type HotRoute struct {
	API         string       `json:"api"`
	Lat         *float64     `json:"lat"`
	Lon         *float64     `json:"lon"`
	Colo        string       `json:"colo"`
	ASN         int64        `json:"asn"`
	Name        string       `json:"name"`
	Total       int          `json:"total"`
	Errors      int          `json:"errors"`
	ErrorRate   float64      `json:"error_rate"`
	ByOutcome   event.Totals `json:"by_outcome"`
	TopStatuses [][2]any     `json:"top_statuses"` // ["522", 1900], most first
	TopPaths    []Path       `json:"top_paths"`
	cs          []*counts    // the route's minutes, until TopPaths is filled
}

// Path is one normalized endpoint, "METHOD /v3/chats/:id"; "other" is the overflow bucket.
type Path struct {
	Path     string         `json:"path"`
	Total    int            `json:"total"`
	Errors   int            `json:"errors"`
	Statuses map[string]int `json:"statuses"`
}

// Response is the GET /api/summary body.
type Response struct {
	AsOf          int64          `json:"as_of"`
	Now           int64          `json:"now"`   // the server's clock; as_of stops when ingest does
	Since         int64          `json:"since"` // process start: earlier minutes are incomplete
	WindowMinutes int            `json:"window_minutes"`
	Filter        Filter         `json:"filter"`
	Total         int            `json:"total"`
	ByOutcome     event.Totals   `json:"by_outcome"`
	Statuses      map[string]int `json:"statuses"`
	PerMinute     []Minute       `json:"per_minute"`
	APIs          []API          `json:"apis"`
	Colos         []Colo         `json:"colos"`
	ASNs          []ASN          `json:"asns"`
	Cities        []City         `json:"cities"`
	HotRoutes     []HotRoute     `json:"hot_routes"`
	Paths         []Path         `json:"paths,omitempty"` // only when a filter is set
}

const (
	topColos, topASNs, topCities, topHot, topStatuses = 20, 20, 50, 15, 5
	topHotPaths, topFilterPaths                       = 5, 10
	hotMinTotal, hotMinRate                           = 20, 0.2
)

// agg is one route's counts summed over the window.
type agg struct {
	out event.Totals
	st  map[uint16]int
	cs  []*counts // one per minute the route appears in
}

// Query summarises the last minutes (1..Window) up to now that match f. Only the page's default query is
// cached. The rest scan the whole window under the lock ingest needs, so they take turns, each holding the
// next back for as long as it ran: ingest keeps at least half the lock, and one scan's garbage exists at a
// time. Query fails only when ctx ends while it waits for its turn.
func (s *Store) Query(ctx context.Context, f Filter, minutes int, now time.Time) (Response, error) {
	if isDefault(f, minutes) {
		return s.query(f, minutes, now), nil
	}
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return Response{}, ctx.Err()
	}
	start := time.Now()
	defer func() { time.AfterFunc(time.Since(start), func() { <-s.turn }) }()
	return s.query(f, minutes, now), nil
}

// isDefault reports whether f and minutes are the page's default query, the only one cached.
func isDefault(f Filter, minutes int) bool { return f.zero() && minutes == DefaultMinutes }

func (s *Store) query(f Filter, minutes int, now time.Time) Response {
	// The HTTP handler already rejects other values; this keeps the allocation bounded for any caller.
	if minutes < 1 {
		minutes = 1
	} else if minutes > Window {
		minutes = Window
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cacheable := isDefault(f, minutes)
	if cacheable && s.cached != nil && !now.Before(s.cachedAt) && now.Sub(s.cachedAt) < cacheFor {
		return *s.cached
	}
	res := Response{
		AsOf: now.UnixMilli(), Now: now.UnixMilli(), Since: s.started, WindowMinutes: minutes, Filter: f, Statuses: map[string]int{},
		PerMinute: make([]Minute, Window)[:minutes:minutes], // constant-size make: no request value sizes an allocation
	}
	if s.lastAdd != 0 {
		res.AsOf = min(res.AsOf, s.lastAdd)
	}
	routes := map[route]*agg{}
	nowMin := minuteOf(now)
	for i := range res.PerMinute {
		m := nowMin - int64(minutes-1-i)
		pm := &res.PerMinute[i]
		pm.T = m * 60_000
		b := s.byMinute[m]
		if b == nil {
			continue
		}
		pm.ByAPI = map[string]event.Totals{}
		for k, c := range b.routes {
			if !f.match(k) {
				continue
			}
			a := routes[k]
			if a == nil {
				a = &agg{st: map[uint16]int{}}
				routes[k] = a
			}
			a.out = a.out.Plus(c.out)
			for _, st := range c.st {
				a.st[st.code] += int(st.n)
			}
			a.cs = append(a.cs, c)
			pm.ByAPI[k.api] = pm.ByAPI[k.api].Plus(c.out)
		}
		for _, t := range pm.ByAPI {
			pm.Total += t.Total()
			pm.Errors += t.Errors()
		}
	}
	summarise(&res, routes)
	if !f.zero() {
		var cs []*counts
		for _, a := range routes {
			cs = append(cs, a.cs...)
		}
		res.Paths = topPaths(cs, topFilterPaths)
	}
	if cacheable {
		cp := res
		s.cached, s.cachedAt = &cp, now
	}
	return res
}

// summarise fills totals and the ranked lists from per-route sums.
func summarise(res *Response, routes map[route]*agg) {
	apis, colos, asns, cities := map[string]event.Totals{}, map[string]event.Totals{}, map[int64]event.Totals{}, map[[2]int16]event.Totals{}
	res.HotRoutes = []HotRoute{}
	for k, a := range routes {
		res.ByOutcome = res.ByOutcome.Plus(a.out)
		for code, n := range a.st {
			res.Statuses[statusKey(code)] += n
		}
		apis[k.api] = apis[k.api].Plus(a.out)
		if k.colo != "" {
			colos[k.colo] = colos[k.colo].Plus(a.out)
		}
		if k.asn != 0 {
			asns[k.asn] = asns[k.asn].Plus(a.out)
		}
		if k.lat == noLoc {
			continue
		}
		ll := [2]int16{k.lat, k.lon}
		cities[ll] = cities[ll].Plus(a.out)
		if t, e := a.out.Total(), a.out.Errors(); t >= hotMinTotal && float64(e)/float64(t) >= hotMinRate {
			lat, lon := degrees(k.lat), degrees(k.lon)
			res.HotRoutes = append(res.HotRoutes, HotRoute{
				API: k.api, Lat: &lat, Lon: &lon, Colo: k.colo, ASN: k.asn, Name: ASNName(k.asn),
				Total: t, Errors: e, ErrorRate: float64(e) / float64(t), ByOutcome: a.out, TopStatuses: rankStatuses(a.st), cs: a.cs,
			})
		}
	}
	res.Total = res.ByOutcome.Total()
	res.APIs = rank(apis, len(apis), cmp.Compare[string], func(api string, t event.Totals) API {
		return API{API: api, Total: t.Total(), Errors: t.Errors(), ByOutcome: t}
	})
	res.Colos = rank(colos, topColos, cmp.Compare[string], func(c string, t event.Totals) Colo {
		return Colo{Colo: c, Total: t.Total(), Errors: t.Errors()}
	})
	res.ASNs = rank(asns, topASNs, cmp.Compare[int64], func(n int64, t event.Totals) ASN {
		return ASN{ASN: n, Name: ASNName(n), Total: t.Total(), Errors: t.Errors()}
	})
	res.Cities = rank(cities, topCities, func(x, y [2]int16) int { return cmp.Or(cmp.Compare(x[0], y[0]), cmp.Compare(x[1], y[1])) },
		func(ll [2]int16, t event.Totals) City {
			return City{Lat: degrees(ll[0]), Lon: degrees(ll[1]), Total: t.Total(), Errors: t.Errors()}
		})

	slices.SortFunc(res.HotRoutes, func(x, y HotRoute) int {
		return cmp.Or(cmp.Compare(y.Errors, x.Errors), cmp.Compare(y.Total, x.Total), cmp.Compare(x.API, y.API),
			cmp.Compare(*x.Lat, *y.Lat), cmp.Compare(*x.Lon, *y.Lon), cmp.Compare(x.Colo, y.Colo), cmp.Compare(x.ASN, y.ASN))
	})
	res.HotRoutes = res.HotRoutes[:min(len(res.HotRoutes), topHot)]
	for i := range res.HotRoutes {
		h := &res.HotRoutes[i]
		h.TopPaths, h.cs = topPaths(h.cs, topHotPaths), nil
	}
}

// rank turns m into rows, busiest first with ties broken by key, keeping at most n.
func rank[K comparable, R any](m map[K]event.Totals, n int, byKey func(K, K) int, row func(K, event.Totals) R) []R {
	keys := slices.SortedFunc(maps.Keys(m), func(x, y K) int { return cmp.Or(cmp.Compare(m[y].Total(), m[x].Total()), byKey(x, y)) })
	out := make([]R, 0, min(n, len(keys)))
	for _, k := range keys[:min(n, len(keys))] {
		out = append(out, row(k, m[k]))
	}
	return out
}

// topPaths merges the endpoints of cs and returns the n with the most errors.
func topPaths(cs []*counts, n int) []Path {
	byEp := map[string]*Path{}
	for _, c := range cs {
		for _, p := range c.paths {
			t := byEp[p.ep]
			if t == nil {
				t = &Path{Path: p.ep, Statuses: map[string]int{}}
				byEp[p.ep] = t
			}
			t.Total += int(p.total)
			t.Errors += int(p.errors)
			for _, st := range p.st {
				t.Statuses[statusKey(st.code)] += int(st.n)
			}
		}
	}
	out := make([]Path, 0, len(byEp))
	for _, p := range byEp {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(x, y Path) int {
		return cmp.Or(cmp.Compare(y.Errors, x.Errors), cmp.Compare(y.Total, x.Total), cmp.Compare(x.Path, y.Path))
	})
	return out[:min(len(out), n)]
}

// rankStatuses returns the most frequent status codes as ["code", count] pairs.
func rankStatuses(st map[uint16]int) [][2]any {
	codes := slices.SortedFunc(maps.Keys(st), func(x, y uint16) int { return cmp.Or(cmp.Compare(st[y], st[x]), cmp.Compare(x, y)) })
	out := make([][2]any, 0, min(len(codes), topStatuses))
	for _, c := range codes[:min(len(codes), topStatuses)] {
		out = append(out, [2]any{statusKey(c), st[c]})
	}
	return out
}
