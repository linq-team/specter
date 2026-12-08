// Package event turns log records into live map events: one model for Cloudflare
// Logpush, Instant Logs and the generic format, plus the outcome rules and arc sampling.
package event

import (
	"bytes"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Outcome is how a request ended, as the map colors it.
type Outcome string

// The outcomes, in the order Totals lists them.
const (
	OK          Outcome = "ok"
	ClientError Outcome = "client_error"
	ServerError Outcome = "server_error"
	EdgeError   Outcome = "edge_error" // Cloudflare got no response from origin
	Mitigated   Outcome = "mitigated"
)

// IsError reports whether o counts toward error rates: 5xx from origin or edge. 4xx is the client's problem.
func (o Outcome) IsError() bool { return o == ServerError || o == EdgeError }

// Must contain every action listed in docs/architecture.md.
var mitigating = map[string]bool{
	"block": true, "challenge": true, "jschallenge": true, "managedChallenge": true,
	"connectionClose": true, "forceConnectionClose": true,
}

// Coord accepts a JSON string or number; anything unparsable becomes NaN.
type Coord float64

// UnmarshalJSON never fails: a bad coordinate only makes the record unlocated.
func (c *Coord) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(string(bytes.Trim(b, `"`)), 64)
	if err != nil {
		f = math.NaN()
	}
	*c = Coord(f)
	return nil
}

// Nanos is a unix timestamp in nanoseconds, 0 when missing or unparsable.
type Nanos int64

// UnmarshalJSON accepts an RFC 3339 string (Instant Logs) or a unix number in s, ms, us or ns,
// told apart by magnitude (Logpush sends ns). It never fails: a bad timestamp is just missing.
func (n *Nanos) UnmarshalJSON(b []byte) error {
	*n = parseNanos(b)
	return nil
}

func parseNanos(b []byte) Nanos {
	if s, ok := bytes.CutPrefix(b, []byte(`"`)); ok {
		t, err := time.Parse(time.RFC3339Nano, string(bytes.TrimSuffix(s, []byte(`"`))))
		if err != nil || t.UnixNano() <= 0 {
			return 0
		}
		return Nanos(t.UnixNano())
	}
	f, err := strconv.ParseFloat(string(b), 64)
	scale := 1e9 // s
	switch {
	case err != nil || !(f > 0) || f >= math.MaxInt64:
		return 0
	case f >= 1e17: // ns; exact when it is an integer
		if i, err := strconv.ParseInt(string(b), 10, 64); err == nil {
			return Nanos(i)
		}
		return Nanos(f)
	case f >= 1e14: // us
		scale = 1e3
	case f >= 1e11: // ms
		scale = 1e6
	}
	if f*scale >= math.MaxInt64 {
		return 0 // past the year 2262, and Go leaves an overflowing float-to-int conversion undefined
	}
	return Nanos(f * scale)
}

// Time is n as a time.Time; 0 is the unix epoch, which every plausibility check rejects.
func (n Nanos) Time() time.Time { return time.Unix(0, int64(n)) }

// Record is one Logpush http_requests line: exactly the fields the job requests.
type Record struct {
	ClientRequestHost  string   `json:"ClientRequestHost"`
	ClientLatitude     Coord    `json:"ClientLatitude"`
	ClientLongitude    Coord    `json:"ClientLongitude"`
	ClientASN          int64    `json:"ClientASN"`
	EdgeColoCode       string   `json:"EdgeColoCode"`
	EdgeResponseStatus int      `json:"EdgeResponseStatus"`
	SecurityAction     string   `json:"SecurityAction"`
	SecurityActions    []string `json:"SecurityActions"`
	EdgeStartTimestamp Nanos    `json:"EdgeStartTimestamp"`
	// 0 when Cloudflare never got a response from origin.
	OriginResponseStatus int `json:"OriginResponseStatus"`
	// Raw path and query: may hold ids or phone numbers, so only Endpoint() may leave this package.
	ClientRequestPath   string `json:"ClientRequestPath"`
	ClientRequestMethod string `json:"ClientRequestMethod"`
}

// Event is one arc as browsers receive it.
type Event struct {
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	API     string  `json:"api"`
	Outcome Outcome `json:"outcome"`
	Colo    string  `json:"colo"`
	ASN     int64   `json:"asn"`
	T       int64   `json:"t,omitempty"` // request start, unix ms; the browser replays at this pace
	Status  int     `json:"s,omitempty"` // 3-digit EdgeResponseStatus, 0 when missing or invalid
}

// Totals counts requests by outcome. A struct, not a map, so the JSON keeps one shape and order.
type Totals struct {
	OK          int `json:"ok"`
	ClientError int `json:"client_error"`
	ServerError int `json:"server_error"`
	EdgeError   int `json:"edge_error"`
	Mitigated   int `json:"mitigated"`
}

// Add counts n requests that ended in o.
func (t *Totals) Add(o Outcome, n int) {
	switch o {
	case OK:
		t.OK += n
	case ClientError:
		t.ClientError += n
	case ServerError:
		t.ServerError += n
	case EdgeError:
		t.EdgeError += n
	case Mitigated:
		t.Mitigated += n
	}
}

// Plus is the sum of t and u.
func (t Totals) Plus(u Totals) Totals {
	return Totals{t.OK + u.OK, t.ClientError + u.ClientError, t.ServerError + u.ServerError, t.EdgeError + u.EdgeError, t.Mitigated + u.Mitigated}
}

// Total is every request counted.
func (t Totals) Total() int { return t.OK + t.ClientError + t.ServerError + t.EdgeError + t.Mitigated }

// Errors counts the outcomes for which IsError is true.
func (t Totals) Errors() int { return t.ServerError + t.EdgeError }

// Batch is one websocket message: a sample of events and exact totals.
type Batch struct {
	At     int64   `json:"at"` // unix ms when Specter received it; replayed batches keep their time
	Events []Event `json:"events"`
	Totals Totals  `json:"totals"`
	Live   bool    `json:"live,omitempty"` // from Instant Logs, not Logpush
}

// Outcome classifies r: a security action wins over any status.
func (r Record) Outcome() Outcome {
	switch {
	case mitigating[r.SecurityAction] || slices.ContainsFunc(r.SecurityActions, func(a string) bool { return mitigating[a] }):
		return Mitigated
	case r.EdgeResponseStatus >= 600 && r.EdgeResponseStatus < 700:
		return ClientError // SIP global failure, such as 603 Decline: the callee's answer
	case r.EdgeResponseStatus >= 500 && r.OriginResponseStatus == 0:
		return EdgeError
	case r.EdgeResponseStatus >= 500:
		return ServerError
	case r.EdgeResponseStatus >= 400:
		return ClientError
	}
	return OK
}

// Event is r as a browser event for api, with its request time judged against now. located is false
// when Cloudflare has no usable location: Lat and Lon are then 0 and the arc cannot be drawn, but it counts.
func (r Record) Event(api string, now time.Time) (e Event, located bool) {
	e = Event{API: api, Outcome: r.Outcome(), Colo: ValidColo(r.EdgeColoCode), ASN: r.ClientASN, T: r.startMillis(now), Status: r.Status()}
	lat, lon := float64(r.ClientLatitude), float64(r.ClientLongitude)
	if !ValidLatLon(lat, lon) || lat == 0 && lon == 0 { // 0,0 is how Cloudflare says "unknown"
		return e, false
	}
	e.Lat, e.Lon = round1(lat), round1(lon)
	return e, true
}

// ValidLatLon reports whether lat and lon are in range; NaN never is.
func ValidLatLon(lat, lon float64) bool { return math.Abs(lat) <= 90 && math.Abs(lon) <= 180 }

// ValidColo is c when it looks like an IATA-style edge code (2 to 4 of A-Z and 0-9), else "":
// senders are not trusted to bound it.
func ValidColo(c string) string {
	if len(c) < 2 || len(c) > 4 || strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return ""
	}
	return c
}

// Status is EdgeResponseStatus when it is a 3-digit HTTP or SIP code (100 to 699), else 0.
func (r Record) Status() int {
	if r.EdgeResponseStatus < 100 || r.EdgeResponseStatus > 699 {
		return 0
	}
	return r.EdgeResponseStatus
}

// startMillis is 0 (browser plays it on arrival) when the timestamp is missing or implausible.
func (r Record) startMillis(now time.Time) int64 {
	t := r.EdgeStartTimestamp.Time()
	if t.Before(now.Add(-10*time.Minute)) || t.After(now.Add(time.Minute)) {
		return 0
	}
	return t.UnixMilli()
}

// Endpoint is "METHOD /normalized/path", or "" when the sender included neither field.
func (r Record) Endpoint() string {
	if r.ClientRequestPath == "" && r.ClientRequestMethod == "" {
		return ""
	}
	m := r.ClientRequestMethod
	if m == "" || len(m) > 10 || strings.Trim(m, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		m = "OTHER"
	}
	return m + " " + normPath(r.ClientRequestPath)
}

const maxSegments, maxPathLen = 6, 80

// normPath drops the query, replaces id-like segments with ":id" and caps the result, so ids, long
// tokens, emails and phone, card or SSN numbers never reach memory or browsers. Names and short
// tokens look like any other word and pass.
func normPath(p string) string {
	p, _, _ = strings.Cut(p, "?")
	p, _, _ = strings.Cut(p, "#")
	var segs []string
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" {
			continue
		}
		if len(segs) == maxSegments {
			segs = append(segs, "...")
			break
		}
		if idLike(seg) {
			seg = ":id"
		}
		segs = append(segs, seg)
	}
	out := "/" + strings.Join(segs, "/")
	if len(out) > maxPathLen {
		out = strings.ToValidUTF8(out[:maxPathLen], "")
	}
	return out
}

func idLike(seg string) bool {
	digits, letters, hex := 0, 0, true
	for _, c := range seg {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F':
			letters++
		case c >= 'g' && c <= 'z' || c >= 'G' && c <= 'Z':
			letters++
			hex = false
		default:
			hex = false
		}
	}
	return digits == len(seg) || // numeric id
		digits >= 7 || // a phone, card or SSN however it is written: +1 (555) 123-4567, tel:+1555..., 4111-1111-...
		uuidRe.MatchString(seg) ||
		hex && len(seg) >= 16 ||
		len(seg) >= 20 && digits > 0 && letters > 0 || // base64 or opaque token
		strings.Contains(seg, "@") || strings.Contains(seg, "%40") // email
}

var uuidRe = regexp.MustCompile("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$")

// round1 rounds to 0.1 degree (about 11 km): plenty for a map, too coarse to find anyone.
func round1(f float64) float64 { return math.Round(f*10) / 10 }

// Cap keeps at most limit events: non-OK first, stride-sampled, with at least
// 10% of limit kept for OK events when there are any.
func Cap(events []Event, limit int) []Event {
	if len(events) <= limit {
		return events
	}
	var bad, ok []Event
	for _, e := range events {
		if e.Outcome == OK {
			ok = append(ok, e)
		} else {
			bad = append(bad, e)
		}
	}
	nBad := min(len(bad), limit-min(len(ok), (limit+9)/10))
	return append(stride(bad, nBad), stride(ok, limit-nBad)...)
}

// stride picks n events spread evenly across es.
func stride(es []Event, n int) []Event {
	n = min(n, len(es))
	out := make([]Event, n)
	for i := range n {
		out[i] = es[i*len(es)/n]
	}
	return out
}
