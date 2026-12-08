package ingest

import (
	"bytes"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/testutil"
)

const otlpTS = "1791990367123000000" // 2026-10-14T15:06:07.123Z

// otlpDoc is one request: one resource with attributes res, one scope holding recs.
func otlpDoc(res string, recs ...string) string {
	return `{"resourceLogs":[{"resource":{"attributes":[` + res + `]},"scopeLogs":[{"logRecords":[` +
		strings.Join(recs, ",") + `]}]}]}`
}

// kv is one attribute; value is the inside of its AnyValue, for example `"intValue":"200"`.
func kv(key, value string) string { return `{"key":"` + key + `","value":{` + value + `}}` }

// logRec is one record at otlpTS with attrs.
func logRec(attrs ...string) string {
	return `{"timeUnixNano":"` + otlpTS + `","attributes":[` + strings.Join(attrs, ",") + `]}`
}

var (
	hostAttr = kv("specter.host", `"stringValue":"api.example.com"`)
	okAttr   = kv("specter.status", `"intValue":"200"`)
	latAttr  = kv("geo.location.lat", `"doubleValue":51.5`)
	lonAttr  = kv("geo.location.lon", `"doubleValue":-0.12`)
)

func otlpRecords(t *testing.T, body string) ([]event.Record, int, error) {
	t.Helper()
	var recs []event.Record
	bad, err := OTLPLogs(strings.NewReader(body), 1<<20, func(r event.Record) { recs = append(recs, r) })
	return recs, bad, err
}

func TestOTLPValues(t *testing.T) {
	t.Parallel()
	located := []string{hostAttr, latAttr, lonAttr}
	for _, c := range []struct {
		name string
		doc  string
		want func(event.Record) bool // nil: the record is bad
	}{
		{"intValue as a string", otlpDoc("", logRec(append(located, okAttr)...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 && r.OriginResponseStatus == 200 }},
		{"intValue as a number", otlpDoc("", logRec(append(located, kv("specter.status", `"intValue":200`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 }},
		{"status from an integral doubleValue", otlpDoc("", logRec(append(located, kv("specter.status", `"doubleValue":200.0`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 }},
		{"status from a decimal stringValue", otlpDoc("", logRec(append(located, kv("specter.status", `"stringValue":"603"`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 603 && r.Outcome() == event.ClientError }},
		{"fractional status is unset", otlpDoc("", logRec(append(located, kv("specter.status", `"doubleValue":200.5`))...)), nil},
		{"status out of range", otlpDoc("", logRec(append(located, kv("specter.status", `"intValue":"700"`))...)), nil},
		{"status beyond 32 bits", otlpDoc("", logRec(append(located, kv("specter.status", `"intValue":"4294967496"`))...)), nil},
		{"doubleValue as a string", otlpDoc("", logRec(hostAttr, okAttr, kv("geo.location.lat", `"doubleValue":"1.5"`), lonAttr)),
			func(r event.Record) bool { return r.ClientLatitude == 1.5 }},
		{"coordinate from intValue", otlpDoc("", logRec(hostAttr, okAttr, kv("geo.location.lat", `"intValue":"51"`), lonAttr)),
			func(r event.Record) bool { return r.ClientLatitude == 51 }},
		{"NaN coordinate: kept, not drawn", otlpDoc("", logRec(hostAttr, okAttr, kv("geo.location.lat", `"doubleValue":"NaN"`), lonAttr)),
			func(r event.Record) bool {
				_, ok := r.Event("api", time.Now())
				return !ok && math.IsNaN(float64(r.ClientLatitude))
			}},
		{"no coordinate", otlpDoc("", logRec(hostAttr, okAttr, latAttr)), nil},
		{"NaN on an unmapped key", otlpDoc("", logRec(append(located, okAttr, kv("app.ratio", `"doubleValue":"NaN"`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 }},
		{"a bad record value keeps the resource's", otlpDoc(okAttr, logRec(append(located, kv("specter.status", `"stringValue":"abc"`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 }},
		{"a bad later value keeps the earlier", otlpDoc("", logRec(append(located, okAttr, kv("specter.status", `"boolValue":true`))...)),
			func(r event.Record) bool { return r.EdgeResponseStatus == 200 }},
		{"an empty host keeps the resource's", otlpDoc(hostAttr, logRec(okAttr, latAttr, lonAttr, kv("specter.host", `"stringValue":""`))),
			func(r event.Record) bool { return r.ClientRequestHost == "api.example.com" }},
		{"record beats resource", otlpDoc(kv("specter.host", `"stringValue":"www.example.com"`)+","+kv("specter.status", `"intValue":"500"`),
			logRec(append(located, okAttr)...)),
			func(r event.Record) bool {
				return r.ClientRequestHost == "api.example.com" && r.EdgeResponseStatus == 200
			}},
		{"semantic conventions as fallbacks", otlpDoc("", logRec(latAttr, lonAttr,
			kv("server.address", `"stringValue":"api.example.com"`), kv("http.response.status_code", `"intValue":"404"`),
			kv("http.request.method", `"stringValue":"PUT"`), kv("url.path", `"stringValue":"/v1/users/42"`))),
			func(r event.Record) bool {
				return r.ClientRequestHost == "api.example.com" && r.EdgeResponseStatus == 404 &&
					r.ClientRequestMethod == "PUT" && r.ClientRequestPath == "/v1/users/42"
			}},
		{"specter.* beats semantic conventions, even from the resource", otlpDoc(hostAttr, logRec(latAttr, lonAttr, okAttr,
			kv("server.address", `"stringValue":"www.example.com"`), kv("http.response.status_code", `"intValue":"500"`),
			kv("specter.path", `"stringValue":"/a"`), kv("url.path", `"stringValue":"/b"`))),
			func(r event.Record) bool {
				return r.ClientRequestHost == "api.example.com" && r.EdgeResponseStatus == 200 && r.ClientRequestPath == "/a"
			}},
		{"every field", otlpDoc(hostAttr+","+kv("specter.colo", `"stringValue":"lhr"`), logRec(latAttr, lonAttr,
			kv("specter.status", `"intValue":"502"`), kv("specter.origin_status", `"intValue":"0"`), kv("specter.method", `"stringValue":"INVITE"`),
			kv("specter.path", `"stringValue":"/v1/calls/1"`), kv("specter.asn", `"intValue":"64500"`))),
			func(r event.Record) bool {
				return r.EdgeColoCode == "LHR" && r.ClientASN == 64500 && r.ClientRequestMethod == "INVITE" &&
					r.OriginResponseStatus == 0 && r.Outcome() == event.EdgeError && int64(r.EdgeStartTimestamp) == 1791990367123000000
			}},
		{"blocked", otlpDoc("", logRec(append(located, kv("specter.status", `"intValue":"403"`), kv("specter.blocked", `"boolValue":true`))...)),
			func(r event.Record) bool { return r.Outcome() == event.Mitigated }},
		{"observed time when time is missing", otlpDoc("", `{"observedTimeUnixNano":"1791990367000000000","attributes":[`+
			strings.Join(append(located, okAttr), ",")+`]}`),
			func(r event.Record) bool { return r.EdgeStartTimestamp == 1791990367000000000 }},
		{"observed time when time is 0", otlpDoc("", `{"timeUnixNano":"0","observedTimeUnixNano":1791990367000000000,"attributes":[`+
			strings.Join(append(located, okAttr), ",")+`]}`),
			func(r event.Record) bool { return r.EdgeStartTimestamp == 1791990367000000000 }},
		{"no time", otlpDoc("", `{"attributes":[`+strings.Join(append(located, okAttr), ",")+`]}`), nil},
	} {
		recs, bad, err := otlpRecords(t, c.doc)
		switch {
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want == nil && (bad != 1 || len(recs) != 0):
			t.Errorf("%s: want bad, got %d records, %d bad", c.name, len(recs), bad)
		case c.want != nil && (bad != 0 || len(recs) != 1 || !c.want(recs[0])):
			t.Errorf("%s: %d bad, %+v", c.name, bad, recs)
		}
	}
}

func TestOTLPDocuments(t *testing.T) {
	t.Parallel()
	good := logRec(hostAttr, okAttr, latAttr, lonAttr)
	for _, c := range []struct {
		name      string
		doc       string
		recs, bad int
		err       bool
	}{
		{"empty body", "", 0, 0, false},
		{"empty request", "{}", 0, 0, false},
		{"null resourceLogs", `{"resourceLogs":null}`, 0, 0, false},
		{"one good, one bad", otlpDoc("", good, logRec(hostAttr)), 1, 1, false},
		{"several resources and scopes", `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + good + `]},{"logRecords":[` + good + `]}]},` +
			`{"resource":{},"scopeLogs":[{"logRecords":[` + good + `]}]}]}`, 3, 0, false},
		{"scopeLogs before resource", `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + logRec(latAttr, lonAttr) + `]}],` +
			`"resource":{"attributes":[` + hostAttr + "," + okAttr + `]}}]}`, 1, 0, false},
		{"bodies, unknown fields and nested values are skipped", `{"resourceLogs":[{"schemaUrl":"x","resource":{"attributes":[` +
			kv("k8s.pod.labels", `"kvlistValue":{"values":[{"key":"a","value":{"arrayValue":{"values":[{"stringValue":"b"}]}}}]}`) + "," + hostAttr +
			`],"droppedAttributesCount":0},"scopeLogs":[{"scope":{"name":"s","attributes":[` + kv("specter.host", `"stringValue":"x"`) + `]},` +
			`"logRecords":[{"body":{"kvlistValue":{"values":[]}},"severityNumber":9,"traceId":"","attributes":[` +
			strings.Join([]string{okAttr, latAttr, lonAttr, kv("b", `"bytesValue":"AAE="`)}, ",") + `],"timeUnixNano":"` + otlpTS + `"}]}]}],"extra":[1]}`,
			1, 0, false},
		{"broken JSON", `{"resourceLogs":[`, 0, 0, true},
		{"trailing data", `{} {}`, 0, 0, true},
		{"not an object", `[]`, 0, 0, true},
		{"resourceLogs not an array", `{"resourceLogs":{}}`, 0, 0, true},
		{"record not an object", otlpDoc("", "1"), 0, 0, true},
		{"attribute value of the wrong type", otlpDoc("", logRec(kv("specter.host", `"stringValue":1`))), 0, 0, true},
	} {
		recs, bad, err := otlpRecords(t, c.doc)
		if len(recs) != c.recs || bad != c.bad || (err != nil) != c.err {
			t.Errorf("%s: %d records, %d bad, err %v", c.name, len(recs), bad, err)
		}
		for _, r := range recs {
			if r.ClientRequestHost != "api.example.com" || r.EdgeResponseStatus != 200 {
				t.Errorf("%s: %+v", c.name, r)
			}
		}
	}
}

func TestOTLPGzipAndLimit(t *testing.T) {
	t.Parallel()
	doc := otlpDoc("", logRec(hostAttr, okAttr, latAttr, lonAttr))
	var n int
	if bad, err := OTLPLogs(bytes.NewReader(testutil.Gzip(doc)), 1<<20, func(event.Record) { n++ }); err != nil || bad != 0 || n != 1 {
		t.Fatalf("gzip: %d records, %d bad, %v", n, bad, err)
	}
	if _, err := OTLPLogs(strings.NewReader(doc), int64(len(doc)), func(event.Record) {}); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	for _, body := range [][]byte{[]byte(doc), testutil.Gzip(doc)} {
		if _, err := OTLPLogs(bytes.NewReader(body), int64(len(doc)-1), func(event.Record) { t.Fatal("record past the limit") }); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("over the limit: %v", err)
		}
	}
}

// One resource with 100,000 attributes, then 100,000 empty records: the resource is folded once,
// not once per record.
func TestOTLPWideResourceIsFoldedOnce(t *testing.T) {
	t.Parallel()
	attrs := strings.TrimSuffix(strings.Repeat(kv("a", `"intValue":"1"`)+",", 100_000), ",")
	doc := otlpDoc(attrs, strings.TrimSuffix(strings.Repeat("{},", 100_000), ","))
	start := time.Now()
	bad, err := OTLPLogs(strings.NewReader(doc), 8<<20, func(event.Record) {})
	if err != nil || bad != 100_000 {
		t.Fatalf("bad %d err %v", bad, err)
	}
	// Folding per record would be 10^10 attribute steps: many minutes. Linear takes seconds, even under
	// -race on a busy runner, so a minute separates the two without flaking.
	if d := time.Since(start); d > time.Minute {
		t.Fatalf("took %v", d)
	}
}

// testdata/otlp-logs.json is the body (gunzipped) that otelcol-contrib 0.166.0 sent through the
// docs/sources.md snippet for four synthetic access log lines: a file_log receiver and a transform
// that set the specter.* and geo.location.* attributes from them.
func TestOTLPCollectorFixture(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/otlp-logs.json")
	if err != nil {
		t.Fatal(err)
	}
	recs, bad, err := otlpRecords(t, string(b))
	if err != nil || bad != 0 || len(recs) != 4 {
		t.Fatalf("%d records, %d bad, %v", len(recs), bad, err)
	}
	r := recs[0]
	if r.ClientRequestHost != "api.example.com" || r.ClientRequestMethod != "GET" || r.ClientRequestPath != "/v1/users/42" ||
		r.EdgeResponseStatus != 200 || r.ClientLatitude != 51.5 || r.ClientLongitude != -0.12 || r.EdgeColoCode != "LHR" ||
		r.ClientASN != 64500 || r.EdgeStartTimestamp != 1791990367123000000 {
		t.Fatalf("first record %+v", r)
	}
	if recs[1].Outcome() != event.EdgeError || recs[2].Outcome() != event.Mitigated || recs[3].EdgeResponseStatus != 603 || recs[3].Outcome() != event.ClientError {
		t.Fatalf("outcomes %v %v %+v", recs[1].Outcome(), recs[2].Outcome(), recs[3])
	}
}

func FuzzOTLPLogs(f *testing.F) {
	f.Add(otlpDoc(hostAttr, logRec(okAttr, latAttr, lonAttr)))
	f.Add(otlpDoc("", logRec(hostAttr, okAttr, kv("geo.location.lat", `"doubleValue":"NaN"`), kv("geo.location.lon", `"doubleValue":"-Infinity"`))))
	f.Add(otlpDoc("", logRec(hostAttr, kv("specter.status", `"stringValue":"603"`), kv("geo.location.lat", `"intValue":"91"`), lonAttr)))
	f.Add(otlpDoc(kv("m", `"kvlistValue":{"values":[{"key":"specter.host","value":{"stringValue":"x"}}]}`), logRec(okAttr)))
	f.Add(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":-1}]}],"resource":{"attributes":[{}]}}]}`)
	f.Fuzz(func(t *testing.T, doc string) {
		_, _ = OTLPLogs(strings.NewReader(doc), 1<<20, func(r event.Record) {
			if r.ClientRequestHost == "" || r.EdgeStartTimestamp <= 0 || r.EdgeResponseStatus < 100 || r.EdgeResponseStatus > 699 {
				t.Fatalf("accepted without host, ts or a valid status: %+v", r)
			}
			checkRecord(t, r)
		})
	})
}
