# Configuration

This page covers Specter's JSON config file and its environment variables: how hosts map to APIs, plus region
views, panel links and inspect-card links.

## Where the config file comes from

| Situation | Result |
| --- | --- |
| `SPECTER_CONFIG` unset and `/etc/specter/config.json` missing | Built-in demo config (logged as `no config file, using the demo config`) |
| `SPECTER_CONFIG` set but the file is missing or unreadable | Exit 1 (`SPECTER_CONFIG is set but unreadable`), so a broken mount never falls back to the demo |
| File present but invalid | Exit 1 with the reason, for example `config /etc/specter/config.json: apis[0]: name "API" must match [a-z0-9-]{1,32}` |

The demo config is one API named `web` that matches every host, with the origin at 38.9, -77.4 labeled `origin`.

The file is strict JSON. Unknown fields are errors, so a typo fails at startup instead of being ignored.
The file is read once at startup. Restart Specter after changing it (the Helm chart does this for you).

With the Helm chart, put the same structure under `config:` in your values. It is rendered to
`/etc/specter/config.json`.

## Full example

[examples/config.example.json](../examples/config.example.json) uses every top-level field. Docker Compose and the
browser tests run with it, so it stays valid. To start your own, copy it to a file ending in `.local.json`
(git ignores those) and point `SPECTER_CONFIG` at it.

## Fields

| Field | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `title` | string | no | `"Specter"` | Name of this deployment in the page title, heading and messages. |
| `apis` | array | yes | | Routing rules. At least one. See [apis](#apis). |
| `links` | array | no | `[]` | Links in the panel, such as dashboards and runbooks. See [links](#links). |
| `origin` | object | yes | | Where every arc ends. See [origin](#origin). |
| `views` | array | no | `[]` | Extra region buttons. See [views](#views). |
| `drilldowns` | array | no | `[]` | Links and notes in the inspect card. See [drilldowns](#drilldowns). |
| `identityHeader` | string | no | `""` | Request header that identifies a viewer for the per-viewer cap. See [Viewer limits](#viewer-limits). |
| `trustForwardedFor` | bool | no | `false` | Use the rightmost `X-Forwarded-For` hop as the viewer's IP. See [Viewer limits](#viewer-limits). |
| `maxViewers` | int | no | `200` | Open map connections in total, across all viewers. `0` means the default. Must not be negative. |
| `perViewer` | int | no | `5` | Open map connections per viewer. `0` means the default. Must not be negative. |

### apis

Each rule assigns matching requests to a named API. Rules are tried in order and the first match wins.
Requests that match no rule are ignored: they are not drawn or counted.

| Key | Required | Description |
| --- | --- | --- |
| `name` | yes | Stable id used in events, `/api/summary` and drill-downs. Must match `[a-z0-9-]{1,32}`. |
| `label` | no | Display text. Defaults to `name`. |
| `hosts` | yes | Non-empty list of hosts. Case-insensitive exact match. `"*"` matches any host. Empty strings are rejected. |
| `pathPrefixes` | no | When set, the rule only matches request paths that start with one of these. Each must start with `/`. |

Several rules may share a `name`. They then count as one API, and the first rule's `label` is shown.

**Path-prefix routing.** One host can be split into several APIs. Put the narrower rule first:

```json
"apis": [
  {"name": "admin", "label": "Admin API", "hosts": ["api.example.com"], "pathPrefixes": ["/admin/", "/v2/admin/"]},
  {"name": "api", "label": "API", "hosts": ["api.example.com"]}
]
```

`GET api.example.com/admin/users` counts as `admin`. `GET api.example.com/v1/users` counts as `api`.
Prefix matching is a plain string prefix, so `/admin` would also match `/administrators/`. End prefixes with `/`
when that matters.

**Catch-all.** A final rule with `"hosts": ["*"]` collects everything else.
Note for Cloudflare Instant Logs: if any rule uses `"*"`, Specter subscribes to every host in the zone
instead of only the hosts you listed. See [cloudflare.md](cloudflare.md#instant-logs).

### links

Links shown in the panel, for the places your team goes next: dashboards, status pages, runbooks.

| Key | Required | Description |
| --- | --- | --- |
| `label` | yes | Link text. |
| `url` | yes | `http://` or `https://` URL. Other schemes are rejected at startup. May contain `{from}` and `{to}` (the page's window as unix milliseconds). |

```json
"links": [
  {"label": "Grafana dashboard", "url": "https://grafana.example.com/d/api?from={from}&to={to}"},
  {"label": "Runbook", "url": "https://wiki.example.com/runbooks/api"}
]
```

### origin

| Key | Required | Description |
| --- | --- | --- |
| `lat` | yes | Latitude, -90 to 90. |
| `lon` | yes | Longitude, -180 to 180. |
| `label` | no | Text drawn next to the origin dot, for example a region name. |

Clients within about 1.5 degrees of the origin are drawn as a ring at the origin instead of a zero-length arc.

### views

Region buttons next to the always-present `World` view.

| Key | Required | Description |
| --- | --- | --- |
| `name` | yes | Button text. Also usable as the URL hash, for example `/#US` or `/#Europe`. |
| `bounds` | yes | `[[west, south], [east, north]]` in degrees. South must be less than north. |

```json
"views": [
  {"name": "US", "bounds": [[-128, 23], [-65, 50]]},
  {"name": "Europe", "bounds": [[-12, 35], [32, 60]]}
]
```

### drilldowns

Links and notes shown in the click-to-inspect card. Use them to jump from the map to your log search,
dashboards or runbooks with the card's selection filled in.

| Key | Required | Description |
| --- | --- | --- |
| `label` | yes | Link text. |
| `url` | one of `url`, `text` | `http://` or `https://` URL. Other schemes are rejected at startup. May contain placeholders. |
| `text` | one of `url`, `text` | A note shown next to the link, or on its own when there is no `url`. |
| `apis` | no | Only show this entry when the card covers one of these API names. Each name must exist in `apis`. |

Placeholders in `url` are replaced and URL-encoded when the card opens. Unknown placeholders are left as they are.

| Placeholder | Value |
| --- | --- |
| `{api}` | Selected API name, empty when the card covers all APIs |
| `{host}` | First non-`*` host of the selected API, or of the busiest API in the card |
| `{colo}` | Selected edge location code, for example `LHR` |
| `{asn}` | Selected network number |
| `{lat}`, `{lon}` | Selected client location |
| `{from}`, `{to}` | Card window as unix milliseconds |
| `{path}` | Top failing endpoint in the card, for example `GET /v1/users/:id`. May be empty. |

Example with a per-API link, a Grafana Explore query, a Cloudflare dashboard link and a plain note:

```json
"drilldowns": [
  {"label": "API dashboard", "url": "https://grafana.example.com/d/api?from={from}&to={to}", "apis": ["api", "partner"]},
  {"label": "Logs in Grafana", "url": "https://grafana.example.com/explore?schemaVersion=1&panes=%7B%22a%22%3A%7B%22datasource%22%3A%22loki%22%2C%22queries%22%3A%5B%7B%22refId%22%3A%22A%22%2C%22expr%22%3A%22%7Bhost%3D%5C%22{host}%5C%22%7D%22%7D%5D%2C%22range%22%3A%7B%22from%22%3A%22{from}%22%2C%22to%22%3A%22{to}%22%7D%7D%7D"},
  {"label": "Cloudflare security analytics", "url": "https://dash.cloudflare.com/<account-id>/example.com/security/analytics"},
  {"label": "On call", "text": "Page the API team in #api-oncall for sustained 5xx."}
]
```

The Grafana example is an Explore link with a Loki query. Its `panes` value is URL-encoded JSON with the
placeholders left as plain `{host}`, `{from}` and `{to}`, so they are filled in and encoded for you.
To make your own, open Explore with the query you want, copy the URL and swap the values for placeholders.
Cloudflare dashboard links take the account id and zone in the path; copy one from your browser.

Never put credentials (API keys, tokens, passwords) in `links[].url`, `drilldowns[].url` or `text`. `/config.json` is public
to anyone who can load the page.

### Viewer limits

Each open map tab holds one websocket. Specter caps them:

- `maxViewers`: total connections. Over the cap, new connections get HTTP 503.
- `perViewer`: connections per viewer. Over the cap, the page shows "paused: too many Specter tabs open, close
  one", with your `title` in place of Specter.

`maxViewers` is one global cap. Before you put the map on the internet, read
[the login rules](authentication.md#rules-that-always-apply).

A viewer is identified by, in order:

1. The `identityHeader` request header, when configured and present on the request.
2. The rightmost `X-Forwarded-For` hop, when `trustForwardedFor` is `true` and that hop is an IP address.
   This is the address your nearest proxy appended. If the request has several `X-Forwarded-For` lines, the
   last line counts.
3. The TCP peer address.

Behind a proxy or Cloudflare Tunnel, every viewer without an identity header has the address of the proxy or
the `cloudflared` connector, so they all share its `perViewer` budget. Set `identityHeader` to the header your
auth proxy adds, or set `trustForwardedFor`.
Only enable `trustForwardedFor` when Specter is reachable only through that one proxy. Otherwise a client
can connect directly and send any `X-Forwarded-For` it likes. [authentication.md](authentication.md) lists the
header each common proxy adds.

## What the browser sees

`GET /config.json` returns only the public subset: `title`, `version` (the running build), `apis` (`name`,
`label` and the first exact `host`), `links`, `origin`, `views` and `drilldowns`. `identityHeader`, `trustForwardedFor` and the limits are not exposed.

## Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `SPECTER_CONFIG` | `/etc/specter/config.json` | Path of the config file. When set explicitly, the file must exist. |
| `SPECTER_ADDR` | `:8080` | Listen address. |
| `SPECTER_INGEST_TOKEN` | unset | `POST /ingest` requires `Authorization: Bearer <token>`, otherwise it returns 401. Holds one token, or several separated by commas, any of which is accepted: for rotation, or one token per sender. Spaces around each token are trimmed and empty entries ignored, so a token cannot contain a comma. Required unless `SPECTER_ALLOW_OPEN_INGEST=1`: see [the ingest token](authentication.md#the-ingest-token). |
| `SPECTER_ALLOW_OPEN_INGEST` | unset | `1` starts Specter without an ingest token, so anyone who can reach `/ingest` can draw on the map. For local trials only. |
| `CLOUDFLARE_INSTANT_LOGS_TOKEN` | unset | Cloudflare API token with Zone > Logs > Read. Instant Logs runs only when this and `CLOUDFLARE_ZONE_ID` are both set; setting only one logs a warning. |
| `CLOUDFLARE_ZONE_ID` | unset | Zone to stream Instant Logs from. |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | unset | Full OTLP/HTTP metrics URL, including `/v1/metrics`, for example `http://otel-collector:4318/v1/metrics`. Unset turns metrics push off. |
| `GOMEMLIMIT` | unset | Go's soft memory limit, for example `400MiB`. Unset, Specter derives one from the container's cgroup v2 memory limit; see [memory bounds](architecture.md#memory-bounds). |

Environment variables are read only at start, so restart Specter after changing one. With the Helm chart, put
`SPECTER_INGEST_TOKEN` and `CLOUDFLARE_INSTANT_LOGS_TOKEN` in the Secret named by `existingSecret`, set
`instantLogs.zoneId`, and add `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` through `extraEnv`.
