package ingest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"

	"github.com/linq-team/specter/internal/event"
)

// errShape means valid JSON that is not shaped like an ExportLogsServiceRequest.
var errShape = errors.New("not an OTLP logs request")

// otlpNanos is an OTLP JSON fixed64 time: a decimal string or a number, 0 when missing or unparsable.
type otlpNanos int64

// UnmarshalJSON never fails, so one odd timestamp cannot reject the batch.
func (n *otlpNanos) UnmarshalJSON(b []byte) error {
	v, _ := strconv.ParseInt(string(bytes.Trim(b, `"`)), 10, 64)
	*n = otlpNanos(max(v, 0))
	return nil
}

// otlpNum is an OTLP JSON int64 or double. Both may arrive as strings ("200", "NaN", "1.5").
// It never fails to decode; ok says whether it parsed.
type otlpNum struct {
	f  float64
	ok bool
}

func (n *otlpNum) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(string(bytes.Trim(b, `"`)), 64)
	*n = otlpNum{f, err == nil}
	return nil
}

// otlpValue is an OTLP AnyValue. Only the scalar kinds are read; arrays, maps and bytes are skipped.
type otlpValue struct {
	String *string `json:"stringValue"`
	Bool   *bool   `json:"boolValue"`
	Int    otlpNum `json:"intValue"`
	Double otlpNum `json:"doubleValue"`
}

type otlpAttr struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

// int reads an integer from intValue, an integral doubleValue or a decimal stringValue.
func (v otlpValue) int() (int64, bool) {
	for _, n := range [...]otlpNum{v.Int, v.Double} {
		if n.ok && n.f == math.Trunc(n.f) && math.Abs(n.f) < 1<<53 {
			return int64(n.f), true
		}
	}
	if v.String == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(*v.String, 10, 64)
	return n, err == nil
}

// float reads a coordinate from doubleValue or intValue.
func (v otlpValue) float() (float64, bool) {
	if v.Double.ok {
		return v.Double.f, true
	}
	return v.Int.f, v.Int.ok
}

// otlpFields is one record's mapped attributes: specter.* in g, the semantic-convention fallbacks in sem.
type otlpFields struct{ g, sem generic }

// set maps one attribute. A value that does not parse leaves the field as it was, and
// unmapped attributes are dropped here: nothing else of a record is kept.
func (f *otlpFields) set(a otlpAttr) {
	v := a.Value
	str := func(dst *string) {
		if v.String != nil && *v.String != "" {
			*dst = *v.String
		}
	}
	status := func(dst **int) {
		// Status codes have three digits; anything longer stays unset and the record fails validation.
		if n, ok := v.int(); ok && n >= 0 && n <= 999 {
			i := int(n)
			*dst = &i
		}
	}
	coord := func(dst **float64) {
		if x, ok := v.float(); ok {
			*dst = &x
		}
	}
	switch a.Key {
	case "specter.host":
		str(&f.g.Host)
	case "server.address":
		str(&f.sem.Host)
	case "specter.path":
		str(&f.g.Path)
	case "url.path":
		str(&f.sem.Path)
	case "specter.method":
		str(&f.g.Method)
	case "http.request.method":
		str(&f.sem.Method)
	case "specter.status":
		status(&f.g.Status)
	case "http.response.status_code":
		status(&f.sem.Status)
	case "specter.origin_status":
		status(&f.g.OriginStatus)
	case "specter.colo":
		str(&f.g.Colo)
	case "specter.asn":
		if n, ok := v.int(); ok {
			f.g.ASN = n
		}
	case "specter.blocked":
		if v.Bool != nil {
			f.g.Blocked = *v.Bool
		}
	case "geo.location.lat":
		coord(&f.g.Lat)
	case "geo.location.lon":
		coord(&f.g.Lon)
	}
}

// record applies the fallbacks (any specter.* beats any semantic convention) and the generic rules.
func (f otlpFields) record(ts otlpNanos) (event.Record, error) {
	g := f.g
	g.TS = event.Nanos(ts)
	g.Host = cmp.Or(g.Host, f.sem.Host)
	g.Path = cmp.Or(g.Path, f.sem.Path)
	g.Method = cmp.Or(g.Method, f.sem.Method)
	if g.Status == nil {
		g.Status = f.sem.Status
	}
	return g.record()
}

// otlpWalker reads a request one value at a time, so memory stays flat however many records,
// attributes or empty objects it holds. Decoding it into nested slices costs up to 70 bytes of
// heap per byte of body.
type otlpWalker struct {
	dec         *json.Decoder
	fn          func(event.Record)
	bad         int
	skip, early json.RawMessage
	attr        otlpAttr
	t, o        otlpNanos
}

// value reads the next value. Each object member goes to member, which must read the member's
// value, and each array element to elem. null is empty; anything else is errShape.
func (w *otlpWalker) value(member func(key string) error, elem func() error) error {
	t, err := w.dec.Token()
	if err != nil || t == nil {
		return err
	}
	if t != json.Delim('{') && t != json.Delim('[') || (t == json.Delim('{')) != (member != nil) {
		return errShape
	}
	for err == nil && w.dec.More() {
		if member == nil {
			err = elem()
		} else if t, err = w.dec.Token(); err == nil {
			err = member(t.(string))
		}
	}
	if err != nil {
		return err
	}
	_, err = w.dec.Token() // the closing } or ]
	return err
}

func (w *otlpWalker) skipValue() error { return w.dec.Decode(&w.skip) }

func (w *otlpWalker) request() error {
	return w.value(func(k string) error {
		if k != "resourceLogs" {
			return w.skipValue()
		}
		return w.value(nil, w.resourceLogs)
	}, nil)
}

// resourceLogs reads one ResourceLogs. Its records need its resource first, so scopeLogs that
// come before the resource are buffered.
func (w *otlpWalker) resourceLogs() error {
	var base otlpFields // folded once per resource; each record starts from a copy
	seen := false
	w.early = w.early[:0]
	err := w.value(func(k string) error {
		switch {
		case k == "resource":
			seen = true
			return w.value(func(k string) error {
				if k != "attributes" {
					return w.skipValue()
				}
				return w.attrs(&base)
			}, nil)
		case k == "scopeLogs" && seen:
			return w.scopeLogs(&base)
		case k == "scopeLogs":
			return w.dec.Decode(&w.early)
		}
		return w.skipValue()
	}, nil)
	if err != nil || len(w.early) == 0 {
		return err
	}
	later := &otlpWalker{dec: json.NewDecoder(bytes.NewReader(w.early)), fn: w.fn}
	err = later.scopeLogs(&base)
	w.bad += later.bad
	return err
}

func (w *otlpWalker) scopeLogs(base *otlpFields) error {
	return w.value(nil, func() error {
		return w.value(func(k string) error {
			if k != "logRecords" {
				return w.skipValue()
			}
			return w.value(nil, func() error { return w.record(base) })
		}, nil)
	})
}

// record reads one LogRecord over a copy of its resource's fields, timed by timeUnixNano or else
// observedTimeUnixNano, and passes it on or counts it as bad.
func (w *otlpWalker) record(base *otlpFields) error {
	f := *base
	w.t, w.o = 0, 0
	err := w.value(func(k string) error {
		switch k {
		case "timeUnixNano":
			return w.dec.Decode(&w.t)
		case "observedTimeUnixNano":
			return w.dec.Decode(&w.o)
		case "attributes":
			return w.attrs(&f)
		}
		return w.skipValue()
	}, nil)
	if err != nil {
		return err
	}
	if r, bad := f.record(cmp.Or(w.t, w.o)); bad == nil {
		w.fn(r)
	} else {
		w.bad++
	}
	return nil
}

// attrs folds an attribute array onto f; a later attribute with the same key wins.
func (w *otlpWalker) attrs(f *otlpFields) error {
	return w.value(nil, func() error {
		w.attr = otlpAttr{}
		if err := w.dec.Decode(&w.attr); err != nil {
			return err
		}
		f.set(w.attr)
		return nil
	})
}

// OTLPLogs decodes one OTLP/HTTP JSON logs request (gzip sniffed like Records); an empty body is
// an empty request. Each log record becomes a generic record from its resource's attributes and
// its own (the record's win). Records that fail the generic rules count as bad. limit caps the
// decoded body, which is held whole: a body over it, or not JSON, is refused before any record.
func OTLPLogs(body io.Reader, limit int64, fn func(event.Record)) (bad int, err error) {
	src, done, err := open(body)
	if err != nil {
		return 0, err
	}
	defer done()
	b, err := io.ReadAll(io.LimitReader(src, limit+1))
	switch {
	case err != nil:
		return 0, err
	case int64(len(b)) > limit:
		return 0, ErrTooLarge
	case len(bytes.TrimSpace(b)) == 0:
		return 0, nil
	}
	if err := json.Unmarshal(b, new(struct{})); err != nil { // syntax, and an object at the top
		return 0, err
	}
	w := &otlpWalker{dec: json.NewDecoder(bytes.NewReader(b)), fn: fn}
	err = w.request()
	return w.bad, err
}
