// Package instantlogs streams Cloudflare Instant Logs: about 4s behind, versus Logpush's 20s to 155s.
// A zone allows one session at a time and each lasts at most an hour, so Stream reopens forever.
package instantlogs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/linq-team/specter/internal/event"
)

// Fields match the Logpush job's field_names in terraform.
const fields = "ClientRequestHost,ClientLatitude,ClientLongitude,ClientASN,EdgeColoCode,EdgeResponseStatus," +
	"SecurityAction,EdgeStartTimestamp,OriginResponseStatus,SecurityActions,ClientRequestPath,ClientRequestMethod"

const (
	idle = 2 * time.Minute
	// maxWeight only guards against garbage: Cloudflare's real sampleInterval is far below it,
	// so honest weights are never cut and totals stay true.
	maxWeight = 1_000_000
)

type line struct {
	event.Record
	SampleInterval int `json:"sampleInterval"`
}

// source is one zone's Instant Logs; tests point it at a fake API.
type source struct {
	api, token, zone string
	hosts            []string
	// client bounds the create call and the websocket handshake, so a hung API cannot stall Stream.
	client *http.Client
	// Cloudflare goes silent at the hour without closing the socket, which cost a 2-minute
	// idle wait and a Logpush fallback every hour; rotating first keeps the gap to ~2s.
	lifetime time.Duration
}

// Stream calls fn per record (weight = Cloudflare's sampleInterval, 1 to maxWeight) until ctx ends.
// Empty hosts means every host in the zone.
func Stream(ctx context.Context, token, zone string, hosts []string, fn func(event.Record, int)) {
	src := source{
		api: "https://api.cloudflare.com/client/v4", token: token, zone: zone, hosts: hosts,
		client: &http.Client{Timeout: 30 * time.Second}, lifetime: 59 * time.Minute,
	}
	src.stream(ctx, fn)
}

func (s source) stream(ctx context.Context, fn func(event.Record, int)) {
	backoff := 5 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.session(ctx, fn)
		if ctx.Err() != nil {
			return
		}
		// Lasting the idle timeout means the session opened fine: rotation, or a quiet zone. Reopen now.
		if time.Since(start) >= idle {
			backoff = 5 * time.Second
			slog.Info("instant logs session ended, reopening", "err", err)
			continue
		}
		slog.Warn("instant logs unavailable, Logpush draws the map", "err", err, "retry", backoff)
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func (s source) session(ctx context.Context, fn func(event.Record, int)) error {
	dest, err := s.create(ctx)
	if err != nil {
		return err
	}
	lctx, stop := context.WithTimeout(ctx, s.lifetime)
	defer stop()
	conn, _, err := websocket.Dial(lctx, dest, &websocket.DialOptions{HTTPClient: s.client})
	if err != nil {
		// The session URL alone opens the zone's raw log stream, so it must not reach the logs.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)
	slog.Info("instant logs session open")
	for {
		rctx, cancel := context.WithTimeout(lctx, idle) // a silent session is reopened, not waited on
		_, msg, err := conn.Read(rctx)
		cancel()
		if err != nil {
			return err
		}
		for raw := range bytes.SplitSeq(msg, []byte("\n")) {
			var l line
			if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &l) != nil {
				continue
			}
			// Timestamps are whole seconds; spread each second so arcs do not pulse at 1 Hz.
			if l.EdgeStartTimestamp%1e9 == 0 {
				l.EdgeStartTimestamp += event.Nanos(rand.N(int64(1e9)))
			}
			fn(l.Record, min(max(l.SampleInterval, 1), maxWeight))
		}
	}
}

// create asks Cloudflare for a session and returns its websocket URL.
func (s source) create(ctx context.Context) (string, error) {
	job := map[string]any{"kind": "instant-logs", "fields": fields, "sample": 1}
	if len(s.hosts) > 0 {
		filter, _ := json.Marshal(map[string]any{"where": map[string]any{"key": "ClientRequestHost", "operator": "in", "value": s.hosts}})
		job["filter"] = string(filter)
	}
	body, _ := json.Marshal(job)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+"/zones/"+s.zone+"/logpush/edge/jobs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result struct {
			DestinationConf string `json:"destination_conf"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("create: status %d: %w", resp.StatusCode, err)
	}
	if !out.Success || !strings.HasPrefix(out.Result.DestinationConf, "ws") {
		return "", fmt.Errorf("create: status %d: %+v", resp.StatusCode, out.Errors)
	}
	return out.Result.DestinationConf, nil
}
