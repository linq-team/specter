// Package metrics pushes Specter's ingest counters to the OTel collector as
// OTLP/HTTP JSON, so Grafana can alert when Logpush batches stop arriving.
package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"time"
)

// formats are the values of the format attribute on the ingest counters, one series each.
var formats = [...]string{"logpush", "generic", "otlp"}

// ByFormat counts per ingest format. Unknown formats are not counted, so the series stay fixed.
type ByFormat [len(formats)]atomic.Int64

// Add adds n to format's count.
func (b *ByFormat) Add(format string, n int64) {
	if i := slices.Index(formats[:], format); i >= 0 {
		b[i].Add(n)
	}
}

// Load returns format's count, 0 for an unknown format.
func (b *ByFormat) Load(format string) int64 {
	if i := slices.Index(formats[:], format); i >= 0 {
		return b[i].Load()
	}
	return 0
}

// Counters are cumulative since process start; the last three are gauges.
type Counters struct {
	Batches        ByFormat
	Records        ByFormat
	Truncated      atomic.Int64 // batches cut short after some records were counted
	LiveRecords    atomic.Int64 // Instant Logs records drawn
	LiveLate       atomic.Int64 // Instant Logs records dropped as too late
	ViewersDropped atomic.Int64 // slow viewers disconnected
	Viewers        atomic.Int64
	LiveFresh      atomic.Int64 // 1 while Instant Logs is drawing the arcs
	LogpushLagMs   atomic.Int64 // age of the newest record in the last Logpush batch
}

type attr struct {
	Key   string            `json:"key"`
	Value map[string]string `json:"value"`
}

type dataPoint struct {
	Attributes        []attr `json:"attributes,omitempty"`
	StartTimeUnixNano string `json:"startTimeUnixNano"`
	TimeUnixNano      string `json:"timeUnixNano"`
	AsInt             string `json:"asInt"`
}

type sum struct {
	AggregationTemporality int         `json:"aggregationTemporality"` // 2 = cumulative
	IsMonotonic            bool        `json:"isMonotonic"`
	DataPoints             []dataPoint `json:"dataPoints"`
}

type gauge struct {
	DataPoints []dataPoint `json:"dataPoints"`
}

type metric struct {
	Name  string `json:"name"`
	Unit  string `json:"unit"`
	Sum   *sum   `json:"sum,omitempty"`
	Gauge *gauge `json:"gauge,omitempty"`
}

func point(v int64, start, now time.Time) []dataPoint {
	return []dataPoint{{
		StartTimeUnixNano: strconv.FormatInt(start.UnixNano(), 10),
		TimeUnixNano:      strconv.FormatInt(now.UnixNano(), 10),
		AsInt:             strconv.FormatInt(v, 10),
	}}
}

func counter(name, unit string, v int64, start, now time.Time) metric {
	return metric{Name: name, Unit: unit, Sum: &sum{AggregationTemporality: 2, IsMonotonic: true, DataPoints: point(v, start, now)}}
}

// byFormat sends every format, zeros included, so a series exists before its first batch and
// increase() counts that batch.
func byFormat(name, unit string, b *ByFormat, start, now time.Time) metric {
	m := counter(name, unit, 0, start, now)
	m.Sum.DataPoints = nil
	for i, f := range formats {
		p := point(b[i].Load(), start, now)
		p[0].Attributes = []attr{{Key: "format", Value: map[string]string{"stringValue": f}}}
		m.Sum.DataPoints = append(m.Sum.DataPoints, p...)
	}
	return m
}

func gaugeOf(name, unit string, v int64, start, now time.Time) metric {
	return metric{Name: name, Unit: unit, Gauge: &gauge{DataPoints: point(v, start, now)}}
}

// instance labels each pod's series; without it the replicas overwrite one another.
var instance, _ = os.Hostname()

func payload(c *Counters, start, now time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"resourceMetrics": []any{map[string]any{
			"resource": map[string]any{"attributes": []attr{
				{Key: "service.name", Value: map[string]string{"stringValue": "specter"}},
				{Key: "service.instance.id", Value: map[string]string{"stringValue": instance}},
			}},
			"scopeMetrics": []any{map[string]any{
				"scope": map[string]string{"name": "specter"},
				"metrics": []metric{
					byFormat("specter.ingest.batches", "{batch}", &c.Batches, start, now),
					byFormat("specter.ingest.records", "{record}", &c.Records, start, now),
					counter("specter.ingest.truncated", "{batch}", c.Truncated.Load(), start, now),
					counter("specter.live.records", "{record}", c.LiveRecords.Load(), start, now),
					counter("specter.live.late", "{record}", c.LiveLate.Load(), start, now),
					counter("specter.viewers.dropped", "{viewer}", c.ViewersDropped.Load(), start, now),
					gaugeOf("specter.viewers", "{viewer}", c.Viewers.Load(), start, now),
					gaugeOf("specter.live.fresh", "1", c.LiveFresh.Load(), start, now),
					gaugeOf("specter.logpush.lag", "ms", c.LogpushLagMs.Load(), start, now),
				},
			}},
		}},
	})
}

// Push calls sample (to refresh the gauges), then sends the counters, every interval until ctx ends. Failures
// are logged once per outage; the Grafana alert covers a collector that stays down.
func Push(ctx context.Context, url string, every time.Duration, c *Counters, sample func()) {
	start := time.Now()
	client := &http.Client{Timeout: 10 * time.Second}
	tick := time.NewTicker(every)
	defer tick.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			sample()
			err := send(ctx, client, url, c, start, now)
			if err != nil && !failing {
				slog.Warn("metrics push failing", "err", err)
			} else if err == nil && failing {
				slog.Info("metrics push recovered")
			}
			failing = err != nil
		}
	}
}

func send(ctx context.Context, client *http.Client, url string, c *Counters, start, now time.Time) error {
	body, err := payload(c, start, now)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // drained, so the connection is reused
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("collector returned %d", resp.StatusCode)
	}
	return nil
}
