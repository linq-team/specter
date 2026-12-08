// Package ingest decodes ingest batches: Cloudflare Logpush or generic NDJSON, streamed, and OTLP/HTTP JSON logs.
package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/linq-team/specter/internal/event"
)

// ErrTooLarge means the decoded body, or one line of it, is over the limit.
var ErrTooLarge = errors.New("decoded body too large")

// Decoder turns one NDJSON line into a record; an error counts the line as bad.
type Decoder func(line []byte) (event.Record, error)

// Logpush decodes a Cloudflare Logpush http_requests line.
func Logpush(line []byte) (r event.Record, err error) {
	err = json.Unmarshal(line, &r)
	return r, err
}

var (
	errMissing = errors.New("missing required field")
	errStatus  = errors.New("status is not a 3-digit status code")
)

// generic is one record in the source-neutral format. OTLP log attributes fill the same fields.
type generic struct {
	TS           event.Nanos `json:"ts"`
	Host         string      `json:"host"`
	Path         string      `json:"path"`
	Method       string      `json:"method"`
	Status       *int        `json:"status"`
	OriginStatus *int        `json:"origin_status"`
	Lat          *float64    `json:"lat"`
	Lon          *float64    `json:"lon"`
	Colo         string      `json:"colo"`
	ASN          int64       `json:"asn"`
	Blocked      bool        `json:"blocked"`
}

// Generic decodes the source-neutral format: ts, host, status, lat and lon are required.
func Generic(line []byte) (event.Record, error) {
	var g generic
	if err := json.Unmarshal(line, &g); err != nil {
		return event.Record{}, err
	}
	return g.record()
}

func (g generic) record() (event.Record, error) {
	if g.TS == 0 || g.Host == "" || g.Status == nil || g.Lat == nil || g.Lon == nil {
		return event.Record{}, errMissing
	}
	if *g.Status < 100 || *g.Status > 699 { // 6xx: SIP global failures
		return event.Record{}, errStatus
	}
	r := event.Record{
		ClientRequestHost: g.Host, ClientRequestPath: g.Path, ClientRequestMethod: g.Method,
		EdgeResponseStatus: *g.Status, OriginResponseStatus: *g.Status,
		ClientLatitude: event.Coord(*g.Lat), ClientLongitude: event.Coord(*g.Lon),
		EdgeColoCode: strings.ToUpper(g.Colo), ClientASN: g.ASN, EdgeStartTimestamp: g.TS,
	}
	if g.OriginStatus != nil {
		r.OriginResponseStatus = *g.OriginStatus
	}
	if g.Blocked {
		r.SecurityAction = "block"
	}
	return r, nil
}

// open gunzips when the body starts with gzip magic bytes, whatever the headers say.
func open(body io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReader(body)
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, err
		}
		return zr, func() { zr.Close() }, nil
	}
	return br, func() {}, nil
}

// Records gunzips when the body starts with gzip magic bytes (whatever the
// headers say), then calls fn per record dec accepts. limit caps decoded bytes.
func Records(body io.Reader, limit int64, dec Decoder, fn func(event.Record)) (bad int, err error) {
	src, done, err := open(body)
	if err != nil {
		return 0, err
	}
	defer done()
	lr := &io.LimitedReader{R: src, N: limit + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] != '{' {
			bad++
			continue
		}
		r, err := dec(line)
		if err != nil {
			bad++
			continue
		}
		fn(r)
	}
	if lr.N <= 0 {
		return bad, ErrTooLarge
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return bad + 1, ErrTooLarge // a single line over 1 MiB
		}
		return bad, err
	}
	return bad, nil
}
