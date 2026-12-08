# Architecture

How Specter turns log batches into arcs, what bounds its memory, and what it keeps private. Read it before
changing the data path. Specter is one Go binary with the web page embedded.
It has no database and needs no other service: Instant Logs (the Cloudflare API) and metrics push (an OTLP
collector) are optional.

## Components

```
 Cloudflare Logpush ----------.
 Vector (generic) ------------+--> POST /ingest --> decode --> route to API --+--> summary store --> GET /api/summary
 OTel Collector (OTLP JSON) --'                                               |
 Cloudflare Instant Logs --> live collector (1/s) ----------------------------+--> hub --> GET /ws --> browsers
                                                                                  (replay buffer)
```

| Package | Role |
| --- | --- |
| `cmd/specter` | Reads env and config, wires everything, handles shutdown. |
| `internal/config` | Loads and validates `config.json`; maps host and path to an API. |
| `internal/ingest` | Decodes ingest batches, gzip or plain: NDJSON (Logpush or generic) streamed line by line, and OTLP/HTTP JSON logs one value at a time. |
| `internal/event` | Record model, outcome rules, path normalization, arc sampling. |
| `internal/instantlogs` | Opens and keeps a Cloudflare Instant Logs session. |
| `internal/summary` | Per-minute counts for the last 30 minutes; answers `/api/summary`. |
| `internal/hub` | Fans batches out to browser websockets; per-viewer caps; one-minute replay. |
| `internal/metrics` | Pushes ingest counters over OTLP/HTTP. |
| `internal/server` | HTTP handlers, security headers and the embedded page. |
| `web` | The page: MapLibre (vendored), canvas arcs, self-hosted basemap, edge location coordinates. |

## Data path

1. A batch arrives on `/ingest`. It is decompressed and parsed line by line, never held whole in memory.
   OTLP bodies are one JSON document, held whole while they are decoded.
2. Each record is assigned an API by the first matching `apis` rule. Unmatched records are dropped.
3. Every matched record is counted in the summary store (by minute, API, client location, edge location, network,
   status and normalized endpoint).
4. Arcs are sampled for browsers: at most 500 per batch, errors preferred, with room kept for OK traffic.
   Totals still count every record.
5. The hub sends the batch to every viewer and keeps the last minute for new viewers.
6. The page plays each arc at its real request time plus the largest recent delivery delay, so bursts of
   late data still move at the real pace.

With Instant Logs, records are collected for one second at a time and published (at most 200 arcs per second).
Each record counts as many requests as its Cloudflare `sampleInterval` says; values over 1,000,000 are treated
as garbage and clamped.
While Instant Logs is fresh, Logpush batches only feed the summary, so arcs are not drawn twice.
Generic and OTLP batches (`?format=generic`, `?format=otlp`) always draw their arcs.

## Memory bounds

Everything is capped, so memory does not grow with traffic:

| What | Bound |
| --- | --- |
| Ingest body | 20 MiB compressed, 64 MiB decompressed (streamed), 1 MiB per line, 2 batches at a time, 30 seconds to upload |
| OTLP body | 8 MiB decompressed, held whole and decoded one value at a time, so tiny or empty records and attributes cost no more than large ones. Decoding the worst 8 MiB bodies allocates at most 46 MB in total (measured with Go 1.27; a test fails above 64 MiB), so two at once and the summary's worst case fit in the chart's 512Mi. |
| Summary | 30 minutes, at most 300,000 routes across the window and 25,000 in any one minute, plus one location-less fallback route per API per minute. Records past a cap are counted under that fallback: totals stay exact, but they lose location, edge and network detail, so they drop out of cities, hot routes and filters until older minutes expire. 8 status codes per route-minute (the rest count as `other`). Worst case about 100 MB of heap. |
| Endpoints | 50 per route-minute (the rest count as `other`), 5,000 per minute in total |
| Replay buffer | 1 minute, at most 128 batches |
| Viewers | `maxViewers` total, `perViewer` each, 64 queued messages per viewer (a viewer that falls behind is disconnected and reconnects) |
| Websocket lifetime | About 1 hour (jittered), then the page reconnects |
| Requests | Headers within 10 seconds and at most 64 KiB. Each request is read within 1 minute and answered within 1 minute; websockets are exempt. Idle keep-alive connections close after 2 minutes. |
| Go heap | When `GOMEMLIMIT` is unset, Specter sets Go's soft memory limit to 90% of the container's cgroup v2 memory limit (`memory.max`) and logs `memory limit from cgroup`, so the garbage collector frees memory before the pod is OOM-killed. Without a cgroup v2 limit nothing is set. A `GOMEMLIMIT` you set wins. |

## Privacy

- No client IPs. Logpush is asked for 12 fields, none of them an IP, user agent, header or query string.
  The generic format has no IP field. Locations are rounded to 0.1 degree.
- From OTLP logs, Specter reads only the attributes listed in [sources.md](sources.md#attributes). Log bodies
  and all other attributes are skipped while decoding, never stored or logged.
- Paths are normalized on arrival. The query and fragment are dropped. A path segment becomes `:id` when it is
  any of these:
  - all digits
  - 7 or more digits anywhere in the segment, which catches most phone, card and ID numbers, and dates such as
    `2026-12-06`
  - a UUID
  - a hex string of 16 or more characters
  - an email address (any segment containing `@` or `%40`)
  - an opaque token of 20 or more characters mixing letters and digits

  Names, slugs such as `john.smith` and short tokens are kept. Paths keep their first 6 segments, then `...`,
  and are cut to 80 bytes. Raw paths are never stored or sent to browsers, and live arc events carry no
  path at all.
- Nothing is persisted. Restarting Specter erases everything. For investigations, use your CDN's own log
  analytics, which keep full detail under their own retention rules.
- No third parties in the browser. The basemap, map library, edge location coordinates and network names are
  embedded. The Content Security Policy allows only same-origin requests.

## Design decisions

- A live map does not need storage, so Specter keeps everything in memory and has no history. A database would add
  credentials, migrations and retention of personal data for no live-map benefit. History can come later from a
  second log pipeline into a store of your choice.
- To keep every viewer and every batch consistent, Specter runs [one replica](operations.md#scaling) with one hub.
- To show where traffic enters your CDN, arcs pass through the edge location. `EdgeColoCode` (or `colo`) is an
  airport code. `web/colos.json` maps codes to coordinates from OurAirports (public domain). Unknown codes fall back
  to a direct client -> origin arc.
- Logpush delivers in batches up to 30 seconds apart, and drawing each arc on arrival would make the map pulse.
  Each arc therefore plays at its own timestamp plus the largest delay seen in the last 3 minutes.
- Summing arrivals over a sliding window swings with Logpush's batches, so counters show the last full minute:
  the newest minute that late data can no longer change, from `/api/summary`. A minute counts as full 160 seconds
  after it ends, and only minutes that started after Specter did are complete, so after a start the counters
  read `--` for about 4 to 5 minutes.
- Instant Logs is fast but samples under load and allows [one session per zone](cloudflare.md#instant-logs).
  Logpush is complete but late. Instant Logs draws the arcs and Logpush feeds the counts, so either can fail
  without the map going dark.
- Cloudflare security actions `block`, `challenge`, `jschallenge`, `managedChallenge`, `connectionClose` and
  `forceConnectionClose` count as "Blocked at edge", so blocked and challenged requests stand out.
- Batches are repetitive JSON, so websockets use permessage-deflate without context takeover. It makes them much
  smaller while keeping per-viewer memory flat.
- A connection over the per-viewer cap is accepted and then closed with code 4429, so the page can say "too many
  tabs" instead of a generic failure.
- Arcs are drawn on a canvas over MapLibre, and frame rate and arc count adapt to the device.
