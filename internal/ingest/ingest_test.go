package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/testutil"
)

func collect(t *testing.T, body []byte, limit int64) ([]event.Record, int, error) {
	t.Helper()
	var recs []event.Record
	bad, err := Records(bytes.NewReader(body), limit, Logpush, func(r event.Record) { recs = append(recs, r) })
	return recs, bad, err
}

func TestGzipBySniffing(t *testing.T) {
	t.Parallel()
	recs, bad, err := collect(t, testutil.Gzip("{\"ClientRequestHost\":\"a\"}\n{\"ClientRequestHost\":\"b\"}\n"), 1<<20)
	if err != nil || bad != 0 || len(recs) != 2 || recs[1].ClientRequestHost != "b" {
		t.Fatalf("%+v %d %v", recs, bad, err)
	}
}

func TestPlain(t *testing.T) {
	t.Parallel()
	recs, _, err := collect(t, []byte(`{"ClientRequestHost":"a"}`), 1<<20)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
}

func TestBadLinesCounted(t *testing.T) {
	t.Parallel()
	recs, bad, err := collect(t, []byte("{\"ClientRequestHost\":\"a\"}\n\nnot json\n[1,2]\n{\"ClientRequestHost\":\"b\"}\n"), 1<<20)
	if err != nil || len(recs) != 2 || bad != 2 {
		t.Fatalf("recs %d bad %d err %v", len(recs), bad, err)
	}
}

func TestDecompressionBomb(t *testing.T) {
	t.Parallel()
	_, _, err := collect(t, testutil.Gzip(strings.Repeat("{}\n", 2048)), 1024)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestCorruptGzip(t *testing.T) {
	t.Parallel()
	body := append([]byte{0x1f, 0x8b}, []byte("definitely not gzip")...)
	if _, _, err := collect(t, body, 1<<20); err == nil || errors.Is(err, ErrTooLarge) {
		t.Fatalf("want a decode error, got %v", err)
	}
}

func TestGeneric(t *testing.T) {
	t.Parallel()
	const ns = int64(1791990367123000000) // 2026-10-14T15:06:07.123Z
	body := strings.Join([]string{
		`{"ts":"2026-10-14T15:06:07.123Z","host":"api.example.com","path":"/v1/users/42","method":"GET","status":200,"lat":51.5,"lon":-0.12,"colo":"lhr","asn":2856}`,
		`{"ts":1791990367.123,"host":"a","status":502,"origin_status":0,"lat":1,"lon":2}`,
		`{"ts":1791990367123,"host":"a","status":403,"lat":1,"lon":2,"blocked":true}`,
		`{"ts":1791990367123000000,"host":"a","status":200,"lat":1,"lon":2}`,
		`{"ts":1791990367123000,"host":"a","status":200,"lat":1,"lon":2}`, // us
		`{"ts":1791990367123,"host":"a","status":600,"lat":1,"lon":2}`,    // SIP 6xx
		`{"ts":1791990367123,"host":"a","status":699,"origin_status":0,"lat":1,"lon":2}`,
		`{"host":"a","status":200,"lat":1,"lon":2}`, // no ts
		`{"ts":"yesterday","host":"a","status":200,"lat":1,"lon":2}`,
		`{"ts":1791990367,"status":200,"lat":1,"lon":2}`,    // no host
		`{"ts":1791990367,"host":"a","lat":1,"lon":2}`,      // no status
		`{"ts":1791990367,"host":"a","status":200,"lon":2}`, // no lat
		`{"ts":1791990367,"host":"a","status":9999,"lat":1,"lon":2}`,
		`{"ts":1791990367,"host":"a","status":99,"lat":1,"lon":2}`,
		`{"ts":1791990367,"host":"a","status":700,"lat":1,"lon":2}`,
		`{"ts":1791990367,"host":"a","status":-5,"lat":1,"lon":2}`,
	}, "\n")
	var recs []event.Record
	bad, err := Records(strings.NewReader(body), 1<<20, Generic, func(r event.Record) { recs = append(recs, r) })
	if err != nil || bad != 9 || len(recs) != 7 {
		t.Fatalf("recs %d bad %d err %v", len(recs), bad, err)
	}
	r := recs[0]
	if r.ClientRequestHost != "api.example.com" || r.ClientRequestPath != "/v1/users/42" || r.ClientRequestMethod != "GET" ||
		r.EdgeResponseStatus != 200 || r.OriginResponseStatus != 200 || r.ClientLatitude != 51.5 || r.ClientLongitude != -0.12 ||
		r.EdgeColoCode != "LHR" || r.ClientASN != 2856 || int64(r.EdgeStartTimestamp) != ns || r.Outcome() != event.OK {
		t.Fatalf("mapped %+v", r)
	}
	if recs[1].Outcome() != event.EdgeError || recs[2].Outcome() != event.Mitigated || recs[3].Outcome() != event.OK {
		t.Fatalf("outcomes %v %v %v", recs[1].Outcome(), recs[2].Outcome(), recs[3].Outcome())
	}
	if recs[5].EdgeResponseStatus != 600 || recs[5].Outcome() != event.ClientError || recs[6].Outcome() != event.ClientError {
		t.Fatalf("6xx: %+v %v", recs[5], recs[6].Outcome())
	}
	for i, r := range recs[1:] { // seconds, ms, ns and us all land on the same instant (float ms to the microsecond)
		if d := int64(r.EdgeStartTimestamp) - ns; d < -1000 || d > 1000 {
			t.Errorf("line %d: ts %d, want ~%d", i+2, r.EdgeStartTimestamp, ns)
		}
	}
}

// checkRecord holds for any record a decoder accepts: it can reach browsers without breaking them.
func checkRecord(t *testing.T, r event.Record) {
	e, located := r.Event("api", time.Now())
	if located && !event.ValidLatLon(e.Lat, e.Lon) {
		t.Fatalf("located event out of range: %+v", e)
	}
	if _, err := json.Marshal(e); err != nil { // a NaN would break the whole batch
		t.Fatalf("event does not marshal: %v", err)
	}
	if ep := r.Endpoint(); len(ep) > len("OTHER /")+80 {
		t.Fatalf("endpoint not bounded: %d bytes", len(ep))
	}
}

func FuzzLogpush(f *testing.F) {
	for _, s := range []string{
		`{"ClientRequestHost":"a","ClientLatitude":"51.5","ClientLongitude":"-0.12","EdgeStartTimestamp":1791990367123000000}`,
		`{"ClientLatitude":"NaN","ClientLongitude":1e400,"EdgeColoCode":"<x>","ClientRequestPath":"/a/+15551234567?x"}`,
		`{"SecurityActions":["block"],"EdgeStartTimestamp":"2026-10-14T15:06:07Z"}`,
		`{"ClientLatitude":null}`, `{}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		if r, err := Logpush(line); err == nil {
			checkRecord(t, r)
		}
	})
}

func FuzzGeneric(f *testing.F) {
	for _, s := range []string{
		`{"ts":"2026-10-14T15:06:07.123Z","host":"a","path":"/v1/users/42","method":"GET","status":200,"lat":51.5,"lon":-0.12,"colo":"lhr"}`,
		`{"ts":1791990367.123,"host":"a","status":502,"origin_status":0,"lat":91,"lon":2,"blocked":true}`,
		`{"ts":-1,"host":"a","status":200,"lat":1,"lon":2}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		if r, err := Generic(line); err == nil {
			if r.ClientRequestHost == "" || r.EdgeStartTimestamp <= 0 || r.EdgeResponseStatus < 100 || r.EdgeResponseStatus > 699 {
				t.Fatalf("accepted without host, ts or a valid status: %+v", r)
			}
			checkRecord(t, r)
		}
	})
}

// FuzzRecords streams whole bodies, plain or gzipped, through both decoders: no panic, and
// nothing past the decoded limit is accepted.
func FuzzRecords(f *testing.F) {
	f.Add([]byte("{\"ClientRequestHost\":\"a\"}\n{}\n"), false, int64(1<<20))
	f.Add([]byte("{\"ts\":1,\"host\":\"a\",\"status\":200,\"lat\":1,\"lon\":2}\n"), true, int64(10))
	f.Add([]byte{0x1f, 0x8b, 0, 0}, false, int64(100))
	f.Fuzz(func(t *testing.T, body []byte, gz bool, limit int64) {
		if limit < 0 || limit > 1<<20 {
			limit = 1 << 20
		}
		in := body
		if gz {
			in = testutil.Gzip(string(body))
		}
		sniffed := !gz && len(in) >= 2 && in[0] == 0x1f && in[1] == 0x8b // then body is not what gets decoded
		for _, dec := range []Decoder{Logpush, Generic} {
			_, err := Records(bytes.NewReader(in), limit, dec, func(r event.Record) { checkRecord(t, r) })
			if err == nil && !sniffed && int64(len(body)) > limit {
				t.Fatalf("accepted %d decoded bytes over the %d limit", len(body), limit)
			}
		}
	})
}
