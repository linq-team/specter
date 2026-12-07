// Command specter serves a live map of API traffic fed by CDN logs.
// Configuration is one JSON file plus environment variables; see docs/configuration.md.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/linq-team/specter/internal/config"
	"github.com/linq-team/specter/internal/hub"
	"github.com/linq-team/specter/internal/instantlogs"
	"github.com/linq-team/specter/internal/metrics"
	"github.com/linq-team/specter/internal/server"
	"github.com/linq-team/specter/internal/summary"
	"github.com/linq-team/specter/web"
)

// version is stamped at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

const (
	wsLifetime = time.Hour
	// Distinct summary routes across the 30-minute window (about 100 MB of heap when full), and in any
	// one minute, so a burst cannot use up the window. Each API adds at most one fallback route per minute.
	maxRoutes, maxRoutesPerMinute = 300_000, 25_000
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	context.AfterFunc(ctx, stop) // a second signal during shutdown exits at once
	err := run(ctx, os.Getenv)
	stop()
	if err != nil {
		slog.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// run serves until ctx ends. getenv is os.Getenv outside tests.
func run(ctx context.Context, getenv func(string) string) error {
	slog.Info("starting", "version", version)
	if getenv("GOMEMLIMIT") == "" {
		if limit := memoryLimit("/sys/fs/cgroup/memory.max"); limit > 0 {
			debug.SetMemoryLimit(limit)
			slog.Info("memory limit from cgroup", "bytes", limit)
		}
	}
	addr := cmp.Or(getenv("SPECTER_ADDR"), ":8080")
	cfgPath := cmp.Or(getenv("SPECTER_CONFIG"), "/etc/specter/config.json")
	if _, err := os.Stat(cfgPath); getenv("SPECTER_CONFIG") != "" && err != nil {
		return fmt.Errorf("SPECTER_CONFIG is set but unreadable: %w", err) // a broken mount must not fall back to the demo
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	slog.Info("config", "path", cfgPath, "apis", cfg.Names())
	if cfg.IdentityHeader != "" {
		slog.Warn("identityHeader is trusted as sent: only expose Specter through the proxy that sets it", "header", cfg.IdentityHeader)
	}
	ingestToken := getenv("SPECTER_INGEST_TOKEN")
	if ingestToken != "" && len(server.IngestTokens(ingestToken)) == 0 {
		return errors.New("SPECTER_INGEST_TOKEN holds no token, only commas or spaces: " +
			"set one token, or several separated by commas")
	}
	if ingestToken == "" {
		if getenv("SPECTER_ALLOW_OPEN_INGEST") != "1" {
			return errors.New("SPECTER_INGEST_TOKEN is unset: set it (openssl rand -hex 32 makes one), " +
				"or set SPECTER_ALLOW_OPEN_INGEST=1 to let anyone who can reach POST /ingest draw on the map")
		}
		slog.Warn("SPECTER_ALLOW_OPEN_INGEST=1: anyone who can reach POST /ingest can draw on the map")
	}

	h := hub.New(cfg.MaxViewers, cfg.PerViewer, wsLifetime, hub.Identity(cfg.IdentityHeader, cfg.TrustForwardedFor))
	counters := &metrics.Counters{}
	// Instant Logs is optional: without its token Logpush draws the arcs, ~2.5 minutes behind.
	cfToken, zone := getenv("CLOUDFLARE_INSTANT_LOGS_TOKEN"), getenv("CLOUDFLARE_ZONE_ID")
	var live *server.Live
	if cfToken != "" && zone != "" {
		live = server.NewLive(h, counters, cfg.API)
	}
	srv := newServer(addr, server.Handler(server.Options{
		Hub: h, Static: web.FS, Counters: counters, Summary: summary.New(maxRoutes, maxRoutesPerMinute), Live: live,
		Config: cfg, IngestToken: ingestToken, Version: version,
	}))

	if url := getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"); url != "" {
		go metrics.Push(ctx, url, 30*time.Second, counters, func() {
			counters.Viewers.Store(int64(h.Count()))
			var fresh int64
			if live.Fresh() {
				fresh = 1
			}
			counters.LiveFresh.Store(fresh)
		})
	} else {
		slog.Info("metrics push off: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT unset")
	}
	switch {
	case live != nil:
		go live.Run(ctx)
		go instantlogs.Stream(ctx, cfToken, zone, cfg.Hosts(), live.Add)
	case cfToken != "" || zone != "":
		slog.Warn("instant logs off: set both CLOUDFLARE_INSTANT_LOGS_TOKEN and CLOUDFLARE_ZONE_ID")
	default:
		slog.Info("instant logs off: CLOUDFLARE_INSTANT_LOGS_TOKEN and CLOUDFLARE_ZONE_ID unset")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		h.CloseAll()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			slog.Warn("shutdown", "err", err)
		}
		// Exiting before the viewers' close frames are written would show them 1006 instead of 1001.
		if err := h.Wait(sctx); err != nil {
			slog.Warn("closing viewers", "err", err)
		}
	}()

	slog.Info("listening", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

// newServer bounds every request in time. Websockets outlive these timeouts because hijacking
// a connection clears its deadlines; ingest sets a shorter read deadline of its own.
func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
}

// memoryLimit is 90% of the cgroup v2 memory limit at path, or 0 when there is none. Go fits GOMAXPROCS to
// the container but not the heap, so without it the GC lets garbage grow until the pod is OOM-killed; the
// other 10% is for memory the runtime does not track. shortcut: cgroup v2 only, add v1 if a v1 host matters.
func memoryLimit(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64) // "max" means unlimited
	if err != nil || n <= 0 {
		return 0
	}
	return n / 10 * 9
}
