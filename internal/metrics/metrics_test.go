package metrics

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPayloadIsCumulativeOTLP(t *testing.T) {
	t.Parallel()
	var c Counters
	c.Batches.Add(3)
	c.Records.Add(4200)
	c.Viewers.Store(7)
	c.Truncated.Add(2)
	b, err := payload(&c, time.Unix(100, 0), time.Unix(130, 0))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ResourceMetrics []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						StringValue string `json:"stringValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
			ScopeMetrics []struct {
				Metrics []struct {
					Name  string `json:"name"`
					Unit  string `json:"unit"`
					Gauge struct {
						DataPoints []struct {
							AsInt string `json:"asInt"`
						} `json:"dataPoints"`
					} `json:"gauge"`
					Sum struct {
						AggregationTemporality int  `json:"aggregationTemporality"`
						IsMonotonic            bool `json:"isMonotonic"`
						DataPoints             []struct {
							StartTimeUnixNano string `json:"startTimeUnixNano"`
							TimeUnixNano      string `json:"timeUnixNano"`
							AsInt             string `json:"asInt"`
						} `json:"dataPoints"`
					} `json:"sum"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	rm := doc.ResourceMetrics[0]
	if a := rm.Resource.Attributes; a[0].Value.StringValue != "specter" || a[1].Key != "service.instance.id" || a[1].Value.StringValue == "" {
		t.Fatalf("resource %+v", rm.Resource)
	}
	got := map[string]string{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if len(m.Gauge.DataPoints) > 0 {
			got[m.Name+" "+m.Unit] = m.Gauge.DataPoints[0].AsInt
			continue
		}
		if m.Sum.AggregationTemporality != 2 || !m.Sum.IsMonotonic {
			t.Fatalf("%s is not a cumulative monotonic sum", m.Name)
		}
		dp := m.Sum.DataPoints[0]
		if dp.StartTimeUnixNano != "100000000000" || dp.TimeUnixNano != "130000000000" {
			t.Fatalf("%s times %+v", m.Name, dp)
		}
		got[m.Name+" "+m.Unit] = dp.AsInt
	}
	if got["specter.ingest.batches {batch}"] != "3" || got["specter.ingest.records {record}"] != "4200" || got["specter.viewers {viewer}"] != "7" ||
		got["specter.ingest.truncated {batch}"] != "2" {
		t.Fatalf("metrics %v", got)
	}
}

func TestPushPostsJSON(t *testing.T) {
	t.Parallel()
	bodies := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodies <- string(b)
	}))
	defer srv.Close()
	var c Counters
	c.Batches.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Push(ctx, srv.URL, 20*time.Millisecond, &c, func() {})
	select {
	case b := <-bodies:
		if !strings.Contains(b, `"specter.ingest.batches"`) {
			t.Fatalf("body %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no push")
	}
}

func TestPushSurvivesCollectorDown(*testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	Push(ctx, "http://127.0.0.1:1/v1/metrics", 20*time.Millisecond, &Counters{}, func() {}) // returns when ctx ends, no panic
}
