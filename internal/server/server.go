// Package server is Specter's HTTP surface: ingest, the summary API, the websocket and the page.
package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"mime"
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
	maxOTLP    = 8 << 20  // an OTLP body is one JSON document, held whole while it is decoded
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

// decoders maps the ?format= of POST /ingest to its line decoder. format=otlp is one JSON document, not lines.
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
	// IngestToken is the bearer token POST /ingest requires, or several separated by commas
	// (see IngestTokens); any one of them is accepted. Empty leaves it open.
	IngestToken string
	// Version is the build, shown in /config.json.
	Version string
}

type app struct {
	Options
	tokens [][sha256.Size]byte // of IngestTokens(IngestToken)
	slots  chan struct{}
	public []byte
	names  []string
}

// Handler serves every route.
func Handler(o Options) http.Handler {
	a := &app{Options: o, slots: make(chan struct{}, ingestConcurrency), public: o.Config.Public(o.Version), names: o.Config.Names()}
	for _, t := range IngestTokens(o.IngestToken) {
		a.tokens = append(a.tokens, sha256.Sum256([]byte(t)))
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

// IngestTokens splits SPECTER_INGEST_TOKEN on commas, trims the spaces around each token
// and drops empty entries.
func IngestTokens(s string) []string {
	var out []string
	for t := range strings.SplitSeq(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// authorized checks the bearer token against every configured token. Both sides are hashed
// first and every entry is compared, so the time taken depends neither on the guess nor on
// which token it matches.
func (a *app) authorized(r *http.Request) bool {
	if a.IngestToken == "" {
		return true
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	sum := sha256.Sum256([]byte(strings.TrimSpace(token))) // RFC 6750 allows several spaces after the scheme
	match := 0
	for _, t := range a.tokens {
		match |= subtle.ConstantTimeCompare(sum[:], t[:])
	}
	return strings.EqualFold(scheme, "Bearer") && match == 1
}

func (a *app) serveIngest(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	otlp := format == "otlp"
	fail := http.Error
	if otlp {
		fail = otlpError
	}
	if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	dec, ok := decoders[format]
	switch {
	case otlp:
		if msg := otlpUnsupported(r.Header); msg != "" {
			fail(w, msg, http.StatusUnsupportedMediaType)
			return
		}
	case !ok:
		fail(w, "unknown format", http.StatusBadRequest)
		return
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		fail(w, "busy", http.StatusServiceUnavailable)
		return
	}

	now := time.Now()
	_ = http.NewResponseController(w).SetReadDeadline(now.Add(readTimeout))
	col := newCollector(maxLive)
	var newest event.Nanos
	parsed := 0
	add := func(rec event.Record) {
		parsed++
		api := a.Config.API(rec.ClientRequestHost, rec.ClientRequestPath)
		if api == "" {
			return
		}
		e, located := rec.Event(api, now)
		a.Summary.Add(rec, e, located, now)
		col.add(e, located, 1)
		newest = max(newest, rec.EdgeStartTimestamp)
	}
	body := http.MaxBytesReader(w, r.Body, maxBody)
	var bad int
	var err error
	if otlp {
		bad, err = ingest.OTLPLogs(body, maxOTLP, add)
	} else {
		bad, err = ingest.Records(body, maxDecoded, dec, add)
	}
	var tooBig *http.MaxBytesError
	switch {
	case err != nil && col.seen > 0:
		// The head is already counted, and a 4xx would make Logpush resend it and count it twice: keep it, lose the tail.
		a.Counters.Truncated.Add(1)
		slog.Warn("ingest batch cut short, kept the records before the error", "records", col.seen, "err", err)
	case errors.As(err, &tooBig) || errors.Is(err, ingest.ErrTooLarge):
		fail(w, "too large", http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		fail(w, "bad body", http.StatusBadRequest)
		return
	}
	if bad > 0 {
		slog.Warn("unparsable ingest lines", "count", bad, "format", format)
	}
	switch {
	case col.seen == 0 && bad > 0 && (!otlp || parsed == 0):
		fail(w, "no parsable records", http.StatusBadRequest) // the format broke; let the sender flag it
		return
	case col.seen == 0 && otlp:
		otlpOK(w, bad)
		return
	case col.seen == 0:
		w.Write([]byte("ok")) // includes Logpush's destination validation POST
		return
	}
	kind := cmp.Or(format, "logpush") // the format attribute on the ingest counters
	a.Counters.Batches.Add(kind, 1)
	a.Counters.Records.Add(kind, int64(col.seen))
	logpush := format == ""
	if logpush && newest > 0 { // records without a timestamp would report a 56-year lag
		a.Counters.LogpushLagMs.Store(now.Sub(newest.Time()).Milliseconds())
	}
	if !logpush || !a.Live.Fresh() { // Instant Logs draws Logpush's arcs while it runs; Logpush is the fallback
		col.publish(a.Hub, a.Counters, false)
	}
	if otlp {
		otlpOK(w, bad)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// otlpUnsupported says why an OTLP request's encoding cannot be read, or "" when it can. Gzip is
// detected from the body, so a gzip Content-Encoding needs nothing else.
func otlpUnsupported(h http.Header) string {
	if mt, _, err := mime.ParseMediaType(h.Get("Content-Type")); err != nil || mt != "application/json" {
		return "OTLP/HTTP JSON only: set the exporter's encoding to json"
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))) {
	case "", "identity", "gzip":
		return ""
	}
	return "use gzip or no compression"
}

// otlpError is http.Error for OTLP senders: a JSON google.rpc.Status with only its message.
func otlpError(w http.ResponseWriter, msg string, code int) {
	b, _ := json.Marshal(struct {
		Message string `json:"message"`
	}{msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(b)
}

// otlpOK is the OTLP/HTTP success: an ExportLogsServiceResponse, with partialSuccess when records were rejected.
func otlpOK(w http.ResponseWriter, rejected int) {
	w.Header().Set("Content-Type", "application/json")
	if rejected == 0 {
		w.Write([]byte("{}"))
		return
	}
	fmt.Fprintf(w, `{"partialSuccess":{"rejectedLogRecords":"%d","errorMessage":"%s"}}`, rejected,
		"log records need a time, a host, a status from 100 to 699 and a location; see Specter's docs/sources.md")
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
