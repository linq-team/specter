// Package server is Specter's HTTP surface: ingest, the summary API, the websocket and the page.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/linq-team/specter/internal/config"
	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/ingest"
	"github.com/linq-team/specter/internal/metrics"
	"github.com/linq-team/specter/internal/summary"
)

const (
	maxBody    = 20 << 20 // compressed
	maxDecoded = 64 << 20 // streamed, never held in memory
	maxLive    = 500      // events per batch sent to browsers
	// readTimeout bounds one upload. Generous for senders on slow links; holding a slot that
	// long needs a valid token, since the slot is taken only after the auth check.
	readTimeout = 30 * time.Second
	// Concurrent ingests; more get 503 and Logpush retries them later.
	ingestConcurrency = 2
	// summaryWait bounds how long an uncached summary query waits for its turn before a 503.
	summaryWait = 5 * time.Second
)

const csp = "default-src 'self'; img-src 'self' data: blob:; worker-src 'self'; " +
	"base-uri 'none'; object-src 'none'; form-action 'none'; frame-ancestors 'none'"

// securityHeaders go on every response. The page needs no device APIs and nothing cross-origin.
var securityHeaders = [][2]string{
	{"Content-Security-Policy", csp},
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "no-referrer"},
	{"Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()"},
	{"Cross-Origin-Opener-Policy", "same-origin"},
	{"Cross-Origin-Resource-Policy", "same-origin"},
}

// decoders maps the ?format= of POST /ingest to its line decoder.
var decoders = map[string]ingest.Decoder{"": ingest.Logpush, "generic": ingest.Generic}

// Options wires a server.
type Options struct {
	Hub      *hub.Hub
	Static   fs.FS
	Counters *metrics.Counters
	Summary  *summary.Store
	// Live may be nil (no Instant Logs): Logpush then draws every arc.
	Live   *Live
	Config *config.Config
	// IngestToken is the bearer token POST /ingest requires; empty leaves it open.
	IngestToken string
	// Version is the build, shown in /config.json.
	Version string
}

type app struct {
	Options
	token  *[sha256.Size]byte // of IngestToken; nil when ingest is open
	slots  chan struct{}
	public []byte
	names  []string
}

// Handler serves every route.
func Handler(o Options) http.Handler {
	a := &app{Options: o, slots: make(chan struct{}, ingestConcurrency), public: o.Config.Public(o.Version), names: o.Config.Names()}
	if o.IngestToken != "" {
		sum := sha256.Sum256([]byte(o.IngestToken))
		a.token = &sum
	}
	mux := http.NewServeMux()
	handle(mux, "POST /ingest", a.serveIngest)
	handle(mux, "GET /config.json", a.serveConfig)
	handle(mux, "GET /api/summary", a.serveSummary)
	handle(mux, "GET /ws", o.Hub.ServeHTTP)
	handle(mux, "GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.Handle("GET /", static(o.Static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range securityHeaders {
			w.Header().Set(h[0], h[1])
		}
		mux.ServeHTTP(w, r)
	})
}

// handle registers f for pattern ("METHOD /path") and serves only that literal path:
// the mux also routes escaped forms like /%69ngest to it.
func handle(mux *http.ServeMux, pattern string, f http.HandlerFunc) {
	_, p, _ := strings.Cut(pattern, " ")
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != p {
			http.NotFound(w, r)
			return
		}
		f(w, r)
	})
}

// authorized checks the bearer token. Both sides are hashed first, so the comparison
// takes the same time whatever the length of the guess.
func (a *app) authorized(r *http.Request) bool {
	if a.token == nil {
		return true
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	sum := sha256.Sum256([]byte(token))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(sum[:], a.token[:]) == 1
}

func (a *app) serveIngest(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	dec, ok := decoders[r.URL.Query().Get("format")]
	if !ok {
		http.Error(w, "unknown format", http.StatusBadRequest)
		return
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}

	now := time.Now()
	_ = http.NewResponseController(w).SetReadDeadline(now.Add(readTimeout))
	col := newCollector(maxLive)
	var newest event.Nanos
	bad, err := ingest.Records(http.MaxBytesReader(w, r.Body, maxBody), maxDecoded, dec, func(rec event.Record) {
		api := a.Config.API(rec.ClientRequestHost, rec.ClientRequestPath)
		if api == "" {
			return
		}
		e, located := rec.Event(api, now)
		a.Summary.Add(rec, e, located, now)
		col.add(e, located, 1)
		newest = max(newest, rec.EdgeStartTimestamp)
	})
	var tooBig *http.MaxBytesError
	switch {
	case err != nil && col.seen > 0:
		// The head is already counted, and a 4xx would make Logpush resend it and count it twice: keep it, lose the tail.
		a.Counters.Truncated.Add(1)
		slog.Warn("ingest batch cut short, kept the records before the error", "records", col.seen, "err", err)
	case errors.As(err, &tooBig) || errors.Is(err, ingest.ErrTooLarge):
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if bad > 0 {
		slog.Warn("unparsable ingest lines", "count", bad, "format", r.URL.Query().Get("format"))
	}
	switch {
	case col.seen == 0 && bad > 0:
		http.Error(w, "no parsable records", http.StatusBadRequest) // the format broke; let Logpush flag it
		return
	case col.seen == 0:
		w.Write([]byte("ok")) // includes Logpush's destination validation POST
		return
	}
	a.Counters.Batches.Add(1)
	a.Counters.Records.Add(int64(col.seen))
	logpush := r.URL.Query().Get("format") == ""
	if logpush && newest > 0 { // records without a timestamp would report a 56-year lag
		a.Counters.LogpushLagMs.Store(now.Sub(newest.Time()).Milliseconds())
	}
	if !logpush || !a.Live.Fresh() { // Instant Logs draws Logpush's arcs while it runs; Logpush is the fallback
		col.publish(a.Hub, a.Counters, false)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) serveConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Write(a.public)
}

func (a *app) serveSummary(w http.ResponseWriter, r *http.Request) {
	f, minutes, err := summaryParams(r.URL.Query(), a.names)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryWait)
	defer cancel()
	res, err := a.Summary.Query(ctx, f, minutes, time.Now())
	if err != nil {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	b, _ := json.Marshal(res) // plain structs with finite floats always marshal
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Write(b)
}

// summaryParams validates the GET /api/summary query against the API names; anything malformed is an error.
func summaryParams(q url.Values, apiNames []string) (f summary.Filter, minutes int, err error) {
	bad := func(name string) error { return errors.New("bad " + name) }
	minutes = summary.DefaultMinutes
	if v := q.Get("minutes"); v != "" {
		if minutes, err = strconv.Atoi(v); err != nil || minutes < 1 || minutes > summary.Window {
			return f, 0, bad("minutes")
		}
	}
	if f.API = q.Get("api"); f.API != "" && !slices.Contains(apiNames, f.API) {
		return f, 0, bad("api")
	}
	if v := q.Get("colo"); v != "" {
		if f.Colo = event.ValidColo(strings.ToUpper(v)); f.Colo == "" {
			return f, 0, bad("colo")
		}
	}
	if v := q.Get("asn"); v != "" {
		if f.ASN, err = strconv.ParseInt(v, 10, 64); err != nil || f.ASN < 0 || f.ASN > math.MaxUint32 {
			return f, 0, bad("asn")
		}
	}
	lat, lon := q.Get("lat"), q.Get("lon")
	if (lat == "") != (lon == "") {
		return f, 0, errors.New("lat and lon go together")
	}
	if lat != "" {
		la, err1 := strconv.ParseFloat(lat, 64)
		lo, err2 := strconv.ParseFloat(lon, 64)
		if err1 != nil || err2 != nil || !event.ValidLatLon(la, lo) {
			return f, 0, bad("lat/lon")
		}
		f.Lat, f.Lon = &la, &lo
	}
	return f, minutes, nil
}

// collector samples one batch of events for browsers. Totals count every record;
// events are sampled so memory stays O(limit), with extra non-OK room so Cap still prefers them.
type collector struct {
	totals    event.Totals
	notOK, ok reservoir
	limit     int
	seen      int
}

func newCollector(limit int) *collector {
	return &collector{notOK: reservoir{size: 4 * limit}, ok: reservoir{size: limit}, limit: limit}
}

// add counts e weight times (Instant Logs reports its own sampling interval); only located events are drawn.
func (c *collector) add(e event.Event, located bool, weight int) {
	c.seen++
	c.totals.Add(e.Outcome, weight)
	switch {
	case !located:
	case e.Outcome == event.OK:
		c.ok.add(e)
	default:
		c.notOK.add(e)
	}
}

func (c *collector) publish(h *hub.Hub, counters *metrics.Counters, live bool) {
	events := append(append([]event.Event{}, c.notOK.keep...), c.ok.keep...) // never nil: the page iterates it
	msg, _ := json.Marshal(event.Batch{Live: live, Events: event.Cap(events, c.limit), Totals: c.totals, At: time.Now().UnixMilli()})
	if dropped := h.Publish(msg); dropped > 0 {
		counters.ViewersDropped.Add(int64(dropped))
		slog.Warn("dropped slow viewers", "count", dropped)
	}
}

// reservoir keeps a uniform random sample of at most size events (Algorithm R).
type reservoir struct {
	keep []event.Event
	size int
	n    int
}

func (r *reservoir) add(e event.Event) {
	r.n++
	if len(r.keep) < r.size {
		r.keep = append(r.keep, e)
	} else if i := rand.IntN(r.n); i < r.size {
		r.keep[i] = e
	}
}
