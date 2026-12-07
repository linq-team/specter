# Specter

[![Build](https://github.com/linq-team/specter/actions/workflows/release.yml/badge.svg?branch=main)](https://github.com/linq-team/specter/actions/workflows/release.yml?query=branch%3Amain)
[![OpenSSF Scorecard](https://raw.githubusercontent.com/linq-team/specter/badges/scorecard.svg)](https://scorecard.dev/viewer/?uri=github.com/linq-team/specter)
[![Latest release](https://raw.githubusercontent.com/linq-team/specter/badges/release.svg)](https://github.com/linq-team/specter/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A live world map of your HTTP traffic, drawn from CDN logs. Every request is an arc from the client, through
the edge location that served it, to your origin, colored by outcome: OK, 4xx, 5xx, edge error or blocked.

![Specter in kiosk mode: arcs fly from clients through edge locations to an origin in Virginia, colored by outcome, above live counters](docs/img/demo.gif)

Put it on a wall display, or open it during an incident to see whether errors are global, regional or from
one network. It reads Cloudflare Logpush and Instant Logs directly, OpenTelemetry logs from a collector over
OTLP/HTTP, and ALB, CloudFront, Fastly, nginx or any JSON access log through [Vector](https://vector.dev). It is
one Go binary with the page embedded, keeps everything in memory, and its traffic records carry no client IPs
([privacy](docs/architecture.md#privacy)).
Restart it and every trace is gone.

## Quick start

With Docker, this runs Specter with the [example config](examples/config.example.json) and posts one batch
of fake Cloudflare Logpush records:

```sh
git clone https://github.com/linq-team/specter.git
cd specter
docker compose up --build
```

The sender prints `204 No Content`. Open http://localhost:8080 within a minute of that: arcs come in from
around the world to an origin in Virginia, with a hot route from Denver. A new page replays only the last
minute of traffic, so if the map is quiet, send another batch with `docker compose run --rm sender`.

With Go 1.27.4 or newer and Make, from the same checkout:

```sh
make run      # demo config on :8080, /ingest open without a token (local only)
make sample   # in a second terminal: post 500 fake Logpush records
```

The "Last full minute" counters show `--` for a few minutes after Specter starts
([why](docs/architecture.md#design-decisions)).

## Troubleshoot from the map

Without `?kiosk=1`, the page is for troubleshooting.

The panel lists hot routes. A hot route is one combination of API, client location, network and edge
location. It has at least 20 requests, and 20% or more of them get a 5xx or an edge error.

Click a hot route, or a dot (client location) or square (edge location) on the map. A card opens with that
traffic's outcomes, status codes, networks, failing endpoints and your [drill-down links](#customize-the-page).
The map dims everything else.

The checkboxes filter the page:

- Uncheck an outcome under "Last full minute" to hide its arcs. Its count stays.
- Uncheck an API under "Filter APIs" to remove it from the map, the counters and the hot routes.

![Specter's troubleshooting view: in the US view, a click on the red Denver hot route opens a card with its errors and a drill-down link](docs/img/troubleshoot.gif)

Both animations show the fake sample traffic from the quick start.

## How it works

```mermaid
flowchart LR
  LP["Cloudflare Logpush"] -->|"POST /ingest"| GW
  VEC["Vector<br>ALB, CloudFront, Fastly, nginx, JSON"] -->|"POST /ingest?format=generic"| GW
  OC["OpenTelemetry Collector"] -->|"POST /ingest?format=otlp"| GW
  GW["Cloudflare Tunnel and Access,<br>or your own auth proxy"] --> S["Specter<br>one pod, in memory"]
  IL["Cloudflare Instant Logs<br>(optional)"] -.->|"live stream"| S
  B["Browsers and wall displays"] -->|"page, /api/summary, /ws websocket"| GW
```

Logpush is complete but arrives late ([why the map lags](docs/cloudflare.md#why-the-map-lags-with-logpush-only)).
Instant Logs, when you add it, draws the arcs within seconds while Logpush keeps feeding the counters.
Specter samples arcs from each batch, counts every record, and streams the arcs to every open map over a
websocket. [docs/architecture.md](docs/architecture.md) has the details.

## Deploy

A deployment needs an [ingest token](docs/authentication.md#the-ingest-token).
[docs/authentication.md](docs/authentication.md) also shows how to put a login in front of the map.

On Kubernetes, use the Helm chart at `oci://ghcr.io/linq-team/charts/specter`. The
[chart README](helm/specter/README.md#install) covers the token Secret, your config, and access through a
port-forward, an Ingress or a Cloudflare Tunnel.

Without Kubernetes, run the image `ghcr.io/linq-team/specter` or build the binary. Both read the config from
`/etc/specter/config.json` unless `SPECTER_CONFIG` says otherwise. Start from the example config in your
checkout and set your hosts and origin in it ([configuration](docs/configuration.md)). Replace `<version>`
with a [release](https://github.com/linq-team/specter/releases) such as `0.1.0`:

```sh
cp examples/config.example.json my.local.json   # then set your hosts and origin
export SPECTER_INGEST_TOKEN="$(openssl rand -hex 32)"   # give the same value to your senders

docker run --rm -p 8080:8080 -e SPECTER_INGEST_TOKEN \
  -v "$PWD/my.local.json:/etc/specter/config.json:ro" ghcr.io/linq-team/specter:<version>

# or, from a checkout
go build -o specter ./cmd/specter
SPECTER_CONFIG=my.local.json ./specter
```

Serve Specter at the root of its own hostname, such as `https://specter.example.com/`. The page loads its
files from absolute paths, so a path prefix such as `https://example.com/specter/` does not work.

Then send it traffic:

- Cloudflare: a Logpush job for `http_requests`, plus Instant Logs on Business and Enterprise plans.
  [docs/cloudflare.md](docs/cloudflare.md) has the job settings, a `curl` command and a Terraform module.
- OpenTelemetry: an OpenTelemetry Collector sends logs over OTLP/HTTP JSON. [docs/sources.md](docs/sources.md#opentelemetry-otlphttp-logs)
  has the attributes and a collector config.
- Anything else: [examples/vector](examples/vector/README.md) has Vector configs for ALB, CloudFront,
  Fastly, nginx and JSON logs. To write your own sender, see [docs/sources.md](docs/sources.md).

## Customize the page

Three config fields set the page's name, links and drill-downs:

- `title` names your deployment in the page title and heading.
- `links` adds links to the panel, such as your status page, runbook or a dashboard for the same time window.
- `drilldowns` adds links to the click-to-inspect card, filled in with the selected API, host, edge location,
  network and time window. Use them for a Grafana Explore query, a Cloudflare dashboard or your log search.

Added to a config, they look like this:

```json
"title": "Example Corp edge",
"links": [{"label": "Status page", "url": "https://status.example.com/"}],
"drilldowns": [{"label": "Logs", "url": "https://logs.example.com/search?host={host}&from={from}&to={to}"}]
```

Keep company-specific config out of your fork: name the file `*.local.json` (ignored by git) and run
`SPECTER_CONFIG=my.local.json make run`, or keep it in your deployment config (the chart's `config` value).
Every field and placeholder is in [docs/configuration.md](docs/configuration.md).

## Browser support

The page needs WebGL2 and a browser that runs ES2022 modules: Chrome or Edge 94+, Firefox 93+ or Safari 16.4+.
Without WebGL2 it says so instead of drawing. CI tests only current Chromium, Firefox, WebKit, Chrome and Edge,
so these minimums are not tested. Wall displays often run old browsers: check theirs before you mount one.

## Documentation

| Page | Read it when you want to |
| --- | --- |
| [docs/configuration.md](docs/configuration.md) | Route hosts to APIs, add region views, links and drill-downs, set env vars |
| [docs/cloudflare.md](docs/cloudflare.md) | Set up Logpush, Instant Logs or Cloudflare Tunnel |
| [docs/sources.md](docs/sources.md) | Send traffic from something other than Cloudflare |
| [docs/authentication.md](docs/authentication.md) | Put login in front of the map and protect `/ingest` |
| [docs/kiosk.md](docs/kiosk.md) | Run the map on a wall display |
| [docs/operations.md](docs/operations.md) | Check health, logs and metrics, scale, or fix a problem |
| [docs/architecture.md](docs/architecture.md) | Understand the data path, memory bounds and privacy rules |
| [helm/specter/README.md](helm/specter/README.md) | Install, scale and upgrade the Helm chart |

## Project status

Specter is pre-1.0. Until 1.0, a minor release may rename config fields, Helm values, metrics or log
messages. The [release notes](https://github.com/linq-team/specter/releases) mark breaking changes with `!`
and list any upgrade steps. Only the latest release gets fixes.

## Contributing, security and support

- [CONTRIBUTING.md](CONTRIBUTING.md): dev setup, the checks CI runs, PR titles and releases.
- [SECURITY.md](SECURITY.md): report vulnerabilities privately, never in a public issue.
- [SUPPORT.md](SUPPORT.md): where to ask questions.
- [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md): how we treat each other.

## License

[MIT](LICENSE). Inspired by Shipt's Specter (MIT). No code reused.

Bundled third-party code and data:

- [MapLibre GL JS](https://github.com/maplibre/maplibre-gl-js) in `web/vendor/maplibre` (BSD-3-Clause, see its `LICENSE.txt`).
- Basemap from [Natural Earth](https://www.naturalearthdata.com/) and data center locations from [OurAirports](https://ourairports.com/data/), both public domain.
- AS names from [ipverse/asn-info](https://github.com/ipverse/asn-info) (CC0).
- MaxMind test databases in `examples/vector/testdata` (MIT, see `LICENSE-MIT` there).
