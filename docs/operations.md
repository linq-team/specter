# Operations

Check that a running Specter is healthy, read its logs and metrics, and fix common problems with the
[troubleshooting table](#troubleshooting). Specter keeps everything in memory and writes nothing to disk, so a
restart clears the last 30 minutes of counters and the one-minute replay buffer. Both refill from new traffic.

## Endpoints

| Path | Purpose |
| --- | --- |
| `GET /healthz` | Returns `ok` with 200 while the process serves. Used by the chart's readiness and liveness probes. |
| `POST /ingest` | Log batches: Cloudflare Logpush, `?format=generic` or `?format=otlp` (OpenTelemetry logs). See [sources.md](sources.md). |
| `GET /config.json` | Public part of the config, for the page. |
| `GET /api/summary` | Counters, hot routes and cards. Query: `minutes` (1 to 30, default 15), `api`, `colo`, `asn`, `lat` with `lon`. The page's default query (no filter, 15 minutes) is cached and never waits. Other queries, such as an open card, take turns; one that waits more than 5 seconds gets 503 `busy`. An unknown `api` or a malformed value returns 400, for example `bad minutes`. |
| `GET /ws` | Websocket that streams arcs to the page. |
| `GET /` and its files | The page. Every file's `ETag` names the build, and so does the `?v=` the page loads each file with ([caching](#restarts-and-deploys)). Open pages check `HEAD /boot.js` to [reload after a deploy](#restarts-and-deploys). |

```sh
curl -s http://localhost:8080/healthz
curl -s 'http://localhost:8080/api/summary?minutes=5' | jq '{total, by_outcome, apis}'
```

## Logs

Specter logs JSON lines to stdout. Each line has `time`, `level` and `msg`; the `msg` values below are
stable enough to grep and alert on. Startup messages come first, in order.

| `msg` | Level | Meaning |
| --- | --- | --- |
| `starting` | INFO | Startup: `version` of the build. |
| `memory limit from cgroup` | INFO | Specter set Go's soft memory limit to `bytes`, 90% of the container's limit. See [memory bounds](architecture.md#memory-bounds). |
| `no config file, using the demo config` | WARN | No file at the default path, so the demo config runs. Expected only for trials. |
| `config` | INFO | Config loaded: `path` and API names (`apis`). |
| `identityHeader is trusted as sent: only expose Specter through the proxy that sets it` | WARN | `identityHeader` is set (`header`). Make sure only your auth proxy can reach Specter. |
| `SPECTER_ALLOW_OPEN_INGEST=1: anyone who can reach POST /ingest can draw on the map` | WARN | Running without an ingest token. Expected only for trials. |
| `metrics push off: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT unset` | INFO | No metrics are pushed. |
| `instant logs off: CLOUDFLARE_INSTANT_LOGS_TOKEN and CLOUDFLARE_ZONE_ID unset` | INFO | Logpush draws the arcs. |
| `instant logs off: set both CLOUDFLARE_INSTANT_LOGS_TOKEN and CLOUDFLARE_ZONE_ID` | WARN | Only one of the two is set, so Instant Logs stays off. |
| `listening` | INFO | Serving on `addr`. |
| `exiting` | ERROR | Specter could not start or stopped serving, then exits with status 1. `err` says why; see the next table. |
| `instant logs session open` | INFO | Instant Logs is streaming. |
| `instant logs session ended, reopening` | INFO | Normal hourly session end. |
| `instant logs unavailable, Logpush draws the map` | WARN | Session could not be opened or broke early. `err` says why; `retry` is the backoff. |
| `unparsable ingest lines` | WARN | Lines in a batch, or OTLP log records, failed to parse. `count` and `format` given. |
| `ingest batch cut short, kept the records before the error` | WARN | A batch broke partway, for example a cut-off upload, the 30 second upload limit or the size limit (`err`). The `records` before the break are counted and drawn, the rest of the batch is lost, and the sender gets 204, so it does not resend. Counted in `specter.ingest.truncated`. |
| `dropped slow viewers` | WARN | `count` viewers could not keep up and were disconnected. They reconnect. |
| `metrics push failing` / `metrics push recovered` | WARN / INFO | Logged once per collector outage and once on recovery. |
| `shutdown` | WARN | Graceful shutdown did not finish within 10 seconds. `err` says why. |
| `http: ...` | WARN | Go's HTTP server reporting a broken connection or handler, for example `http: Accept error`. Open an issue if it keeps happening. |

Common `err` values on `exiting`:

| `err` starts with | Fix |
| --- | --- |
| `SPECTER_INGEST_TOKEN is unset` | Set an [ingest token](authentication.md#the-ingest-token). |
| `SPECTER_INGEST_TOKEN holds no token` | The value holds only commas and spaces. Set one token, or several separated by commas. |
| `SPECTER_CONFIG is set but unreadable` | Check the file path and the volume mount. |
| `config <path>: ...` | The config is invalid; the rest of the message names the field. See [configuration.md](configuration.md#where-the-config-file-comes-from). |
| `listen tcp ...` | `SPECTER_ADDR` is invalid or the port is in use. |

```sh
kubectl -n specter logs deploy/specter | grep -E 'exiting|unparsable|cut short|dropped|instant logs|metrics push'
```

## Metrics

Set `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` to the full OTLP/HTTP metrics URL, including the `/v1/metrics` path.
Specter does not append it.

```yaml
# Helm values
extraEnv:
  - name: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT
    value: http://otel-collector.otel:4318/v1/metrics
```

Every 30 seconds Specter pushes OTLP JSON with `service.name=specter` and `service.instance.id` set to the pod name:

| Metric | Type | Meaning |
| --- | --- | --- |
| `specter.ingest.batches` | cumulative counter | Ingest batches with at least one record that matched an API rule, with attribute `format`: `logpush`, `generic` or `otlp` |
| `specter.ingest.records` | cumulative counter | Records in those batches that matched an API rule, with the same `format` attribute |
| `specter.ingest.truncated` | cumulative counter | Batches that broke after some records were counted. The rest of each was lost, see [`ingest batch cut short`](#logs) |
| `specter.live.records` | cumulative counter | Instant Logs records that matched an API and were not late. Records without a usable location count but draw no arc |
| `specter.live.late` | cumulative counter | Instant Logs records dropped for arriving over 20s late |
| `specter.viewers.dropped` | cumulative counter | Viewers disconnected for reading too slowly |
| `specter.viewers` | gauge | Connected viewers |
| `specter.live.fresh` | gauge | 1 while Instant Logs is drawing the arcs, 0 when Logpush is |
| `specter.logpush.lag` | gauge (ms) | Age of the newest record in the last Logpush batch. Generic and OTLP batches do not set it |

In Prometheus-compatible stores these usually appear as `specter_ingest_batches` and `specter_ingest_records`,
possibly with a `_total` suffix, depending on your collector. Counters restart from zero with the process.
Every `format` series is sent from the start, at zero until its first batch, so sum without `format` for the
total.

`grafanaDashboard.enabled` ships a dashboard of these plus pod health, CPU, memory and network for the Grafana
sidecar. Its panels assume the unsuffixed names above.

Alert when batches stop arriving. Logpush sends at least one batch every 30 seconds while there is traffic.
If the count does not rise over 10 minutes, either the feed is broken or the site is quiet. Expect this alert
to fire on quiet periods, and widen the window to suit your traffic:

```promql
sum(increase(specter_ingest_batches[10m])) < 1
```

That sum covers every format, so with a second source posting regularly a stalled Logpush job no longer fires
it. Alert per source instead:

```promql
sum(increase(specter_ingest_batches{format="logpush"}[10m])) < 1
```

The chart can ship this as a Grafana alert (`grafanaAlerts.enabled`, rule `SpecterIngestStalled`; set
`grafanaAlerts.ingestStalled.format` to watch one format), plus
`SpecterDown` and `CloudflaredDegraded` based on kube-state-metrics. Like the dashboard, the rules assume the
unsuffixed metric names. Also enable Cloudflare's email for disabled Logpush jobs (`alert_email` in the
Terraform module).

Truncated batches lose records without the sender noticing, so alert on them too:

```promql
sum(increase(specter_ingest_truncated[1h])) > 0
```

## Scaling

Run exactly one replica. Specter keeps viewers and the replay buffer in one in-memory hub, and the per-minute
summary in one store. A second replica would split both ingest batches and viewers between two processes, so
each viewer would see a fraction of the traffic, and the two would fight over the zone's single
[Instant Logs session](cloudflare.md#instant-logs). The chart has no `replicas` or autoscaling value for
Specter for this reason. The stateless cloudflared connector can scale, and on Karpenter the chart keeps
consolidation from restarting the Specter pod; see the
[chart README](../helm/specter/README.md#scaling-scheduling-and-karpenter).

One replica goes a long way: ingest is streamed and bounded, and arcs are sampled per batch. The limits that
matter for capacity are `maxViewers` (default 200) open map connections, `perViewer` (default 5) per person,
and two concurrent ingest batches (a third gets 503 and the sender retries). Other bounds, including request
timeouts and total memory, are in [architecture.md](architecture.md#memory-bounds). The chart defaults to a
512Mi limit.

## Restarts and deploys

- On SIGTERM, Specter closes all websockets, then shuts down within 10 seconds.
- The chart uses a rolling update with `maxSurge: 1` and `maxUnavailable: 0`, plus a 5 second preStop sleep.
  The new pod is ready before the old one stops, and open pages reconnect to it within seconds.
- Open pages reload onto a new build by themselves. A new pod leaves the build's `ETag` off `/boot.js` for
  its first minute, because the old pod may still answer a few requests and a reload then could mix files
  from both builds. Pages ask again 60 to 90 seconds after they reconnect, so they reload about 1 to 2 minutes
  after the new pod starts. A page that was disconnected during the rollout reloads at its next reconnect
  instead. Pages check a script, not the page, because CDNs such as Cloudflare strip `ETag` from HTML. They
  ask with `HEAD`, which a CDN may pass on as a `GET`, so the hold covers both. A proxy or CDN that strips
  `ETag` from scripts too stops these reloads (see [troubleshooting](#troubleshooting)).
- The page loads every file with the build's tag in its URL (`/app.js?v=<tag>`), sent
  `Cache-Control: public, max-age=31536000, immutable`, so a reload after a deploy always runs the new build's
  code, whatever a CDN or browser caches. The page itself, and files asked for without `?v=` (the deploy
  check, pages of older builds), get `private, no-cache`. CDN settings such as Cloudflare's Browser Cache TTL
  no longer matter, but the CDN's cache key must include the query string (Cloudflare's default, Standard;
  not Ignore Query String). A pod asked for another build's file, as during a rollout, answers 404
  `no-store` (for the entry script `boot.js`, its own copy, which loads nothing). The page then reloads once
  the server answers, revalidating its files first, so even a CDN that caches that answer cannot stop the page loading.
- Logpush retries batches that fail during the switch.
- With Instant Logs, the two pods may briefly take the zone's
  [single session](cloudflare.md#instant-logs) from each other. The pod without it draws arcs from Logpush
  until the old pod exits.
- The new pod starts with empty counters, so the "Last full minute" counters read `--` for a few minutes
  ([why](architecture.md#design-decisions)).
- The chart restarts the specter pod only when its image, config or pod settings change: it hashes the `config`
  value into a pod annotation. A chart version bump alone restarts nothing, and a Specter upgrade leaves the
  cloudflared pods running.

To deploy each release automatically from another repo, see [Releases](../CONTRIBUTING.md#releases).

## Troubleshooting

| Symptom | Check | Fix |
| --- | --- | --- |
| Page says "live, no traffic in the last minute" | Is anything reaching `/ingest`? `specter.ingest.batches` flat? For Logpush: the job's `enabled`, `last_complete`, `last_error` (see [cloudflare.md](cloudflare.md#option-c-dashboard)). | Fix the route to `/ingest` (DNS, tunnel, proxy rule). Re-enable a job Cloudflare disabled after fixing the cause. |
| Sender gets 200 `ok` instead of 204, nothing drawn | Do request hosts (and paths, for `pathPrefixes` rules) match `apis`? Lines with no matching rule are ignored and not counted. | Add the hosts to `apis`, or a `"*"` rule. |
| Arcs drawn but no edge location hop | `colo` codes not in `web/colos.json` | Map edge location names to the airport codes in `web/colos.json`. See [sources.md](sources.md#edge-location-codes). |
| `unparsable ingest lines` in logs | `format` in the log line. For Logpush: field list and `unixnano` timestamps. For generic: required fields, timestamp form. For OTLP: the [attributes](sources.md#attributes) and a time on each record. | Fix the producer. A batch where nothing parses returns 400, which Logpush reports as a delivery error. |
| 401 on `/ingest` | Does the sender send `Authorization: Bearer <same token>`? For Logpush: `header_Authorization=Bearer%20<token>` in the destination, with the space encoded. Did Specter restart after its tokens changed? During a rotation, was the old token removed before every sender switched? | Set the sender's token in `SPECTER_INGEST_TOKEN` (one of its comma separated tokens) and restart Specter. See [rotation](authentication.md#the-ingest-token). |
| Login page or 403 on `/ingest` | An auth proxy in front is catching `/ingest`. | Add a bypass or skip rule for `/ingest`. See [authentication.md](authentication.md). |
| 503 `busy` on `/ingest` | Many senders posting at once. | Senders should retry. Batch more lines into each request so each sender posts less often. |
| 413 on `/ingest` | The body or one line went over the [size limits](architecture.md#memory-bounds) before any record was counted. OTLP requests have their own 8 MiB limit. | Send smaller batches. For a collector, see [batch size](sources.md#batch-size). |
| 415 on `/ingest?format=otlp` | The message says which: the exporter sends protobuf, or compresses with something other than gzip. | Set `encoding: json` and `compression: gzip` (or `none`) on the exporter. See [the collector config](sources.md#collector-config). |
| OTLP sender gets 200 `{}`, nothing drawn | Do the records' `specter.host` values (and paths, for `pathPrefixes` rules) match `apis`? Records with no matching rule are ignored and not counted. | Add the hosts to `apis`, or a `"*"` rule. |
| Counts lower than the sender sent, no 4xx, and `specter.ingest.truncated` rising | `ingest batch cut short` in the logs. A batch broke after some records were counted, and `err` says why. The sender got 204, so it did not resend the rest ([responses](sources.md#responses)). | Send smaller batches, or fix the link so each upload finishes within 30 seconds. |
| Map runs minutes behind | Status line shows "live, data ~Ns behind". With Logpush only, some delay is [normal](cloudflare.md#why-the-map-lags-with-logpush-only). | Add [Instant Logs](cloudflare.md#instant-logs) (Business or Enterprise). If Instant Logs is configured, check the logs for `instant logs unavailable`. It falls back to Logpush and retries on its own. |
| Tunnel hostname does not load | `kubectl -n specter logs deploy/specter-cloudflared` and the tunnel's status in Zero Trust > Networks > Tunnels. | Check the tunnel token, and the public hostname's service URL in [cloudflare.md](cloudflare.md#cloudflare-tunnel). |
| "paused: too many Specter tabs open, close one", with your `title` in place of Specter | Viewers share one identity ([how viewers are identified](configuration.md#viewer-limits)). | Set `identityHeader` or `trustForwardedFor`, or raise `perViewer`. |
| "reconnecting (connection too slow)" | The viewer could not keep up with the feed and was disconnected (`dropped slow viewers` in the logs). | Usually a slow network or an overloaded device. The page reconnects by itself. |
| "reconnecting: server unreachable" | Pod down, proxy not passing websockets, or the viewer's login expired. | Check `/healthz` and that the proxy allows websocket upgrades on `/ws`. Reload the page. |
| "live, counts unavailable, retrying" | The feed is live but `/api/summary` has failed for over a minute. The hot routes note says "Summary unavailable" with the HTTP status. | Check that the proxy passes `/api/summary` with the viewer's login, and the pod's logs. The page keeps polling and recovers by itself. |
| Card says "Could not load the summary (HTTP 503)" | Many cards open at once on a busy instance: their queries [take turns](#endpoints). | Wait: the card retries every 20 seconds. |
| "could not load the page (...), retrying" or "could not load /config.json (...), retrying" | A file failed to load or run: a network or proxy error, or a browser too old for the page. The browser console has the details. | The page retries by itself, up to 5 minutes apart ([how](kiosk.md#how-the-page-recovers)). If it never loads, check the [browser support](../README.md#browser-support). |
| Open pages stay on the old version after a deploy | `curl -sI https://specter.example.com/boot.js \| grep -i etag`, more than a minute after the pod started. No `ETag` means something in front strips it from scripts. | Let the proxy or CDN pass `ETag` on scripts. Stripping it from HTML and JSON, as Cloudflare does, is fine. Until then pages reload only once a day. Pages that loaded Specter 0.1.0 check `HEAD /` instead, so behind Cloudflare they get a new build only at their daily reload. |
| Page loads but `/ws` fails behind a proxy | Proxy rewrites `Host` but not `Origin`. | Set `Origin` to match. See [authentication.md](authentication.md#websocket-origin-check). |
| Blocked requests not shown as "Blocked at edge" | Cloudflare sent a security action Specter does not know. Check `SecurityAction` in your Logpush data. | Open an issue with the value. |
| Pod exits at startup | The `err` of the `exiting` log line. | See [Common `err` values](#logs). |
