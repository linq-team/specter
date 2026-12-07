package server

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linq-team/specter/internal/event"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/metrics"
)

const (
	liveEvery = time.Second
	liveMax   = 200 // events per second to browsers, about what Logpush bursts averaged
	liveStale = 15 * time.Second
	// A few Instant Logs records arrive a minute late; the map delays every arc by the
	// latest one seen in 3 minutes, so stragglers are dropped (Logpush still counts them).
	liveMaxLate = 20 * time.Second
)

// Live publishes Instant Logs records once a second. While it is fresh, Logpush
// batches only feed counters and the summary, so arcs are not drawn twice.
type Live struct {
	h        *hub.Hub
	counters *metrics.Counters
	api      func(host, path string) string
	mu       sync.Mutex
	col      *collector
	last     atomic.Int64 // unix ms of the last record
}

// NewLive publishes to h and counts into c. api names a record's API, "" to ignore it (config.Config.API).
func NewLive(h *hub.Hub, c *metrics.Counters, api func(host, path string) string) *Live {
	return &Live{h: h, counters: c, api: api, col: newCollector(liveMax)}
}

// Add takes one Instant Logs record; weight is its sampleInterval.
func (l *Live) Add(rec event.Record, weight int) {
	api := l.api(rec.ClientRequestHost, rec.ClientRequestPath)
	if api == "" {
		return
	}
	now := time.Now()
	if now.Sub(rec.EdgeStartTimestamp.Time()) > liveMaxLate {
		l.counters.LiveLate.Add(1)
		return
	}
	l.counters.LiveRecords.Add(1)
	e, located := rec.Event(api, now)
	l.mu.Lock()
	l.col.add(e, located, weight)
	l.mu.Unlock()
	l.last.Store(now.UnixMilli())
}

// Fresh reports whether Instant Logs delivered recently. It is false for a nil Live, so callers need no check.
func (l *Live) Fresh() bool {
	return l != nil && time.Since(time.UnixMilli(l.last.Load())) < liveStale
}

// Run publishes the collected records every second until ctx ends.
func (l *Live) Run(ctx context.Context) {
	t := time.NewTicker(liveEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.mu.Lock()
			col := l.col
			l.col = newCollector(liveMax)
			l.mu.Unlock()
			if col.seen > 0 {
				col.publish(l.h, l.counters, true)
			}
		}
	}
}
