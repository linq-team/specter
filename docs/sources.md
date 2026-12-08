# Traffic sources

Traffic sources other than Cloudflare Logpush: the generic format, OpenTelemetry logs, `curl` examples, and
what the responses mean. For ALB, CloudFront, Fastly, nginx or JSON logs, see [Vector](#other-cdns-and-load-balancers).

Specter accepts three formats on `POST /ingest`:

| URL | Format |
| --- | --- |
| `/ingest` | Cloudflare Logpush `http_requests` NDJSON. See [cloudflare.md](cloudflare.md). |
| `/ingest?format=generic` | Generic NDJSON, for any other source. Described below. |
| `/ingest?format=otlp` | OpenTelemetry logs over OTLP/HTTP JSON, from an OpenTelemetry Collector. See [OpenTelemetry](#opentelemetry-otlphttp-logs). |

Any other `format` value returns 400.

## Generic NDJSON format

One JSON object per line. The body may be gzip-compressed (detected from the content, whatever the headers say).

```json
{"ts": "2026-10-14T15:06:07.123Z", "host": "api.example.com", "path": "/v1/users/42", "method": "GET", "status": 200, "origin_status": 200, "lat": 51.5, "lon": -0.12, "colo": "LHR", "asn": 2856, "blocked": false}
```

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `ts` | string or number | yes | When the request happened; arcs play at this time. See [Timestamps](#timestamps). |
| `host` | string | yes | Request host. Matched against `apis` in the [config](configuration.md#apis). |
| `status` | int | yes | Status code returned to the client, from 100 to 699. 6xx is for SIP global failures. |
| `lat` | number | yes | Client latitude. |
| `lon` | number | yes | Client longitude. |
| `path` | string | no | Request path. Used for path-prefix routing and the top endpoints list. Normalized on arrival. |
| `method` | string | no | HTTP method, for example `GET`. |
| `origin_status` | int | no | Status from your origin. Absent means the same as `status`. Use `0` when the edge got no response from the origin. |
| `colo` | string | no | Code of the edge location that served the request: 2 to 4 of A-Z and 0-9, case-insensitive. See [Edge location codes](#edge-location-codes). |
| `asn` | int | no | Client network (autonomous system) number. |
| `blocked` | bool | no | `true` when the edge blocked or challenged the request. |

A line missing a required field, with a `status` outside 100 to 699, or that is not a JSON object, is counted
as unparsable and skipped.
Unknown fields are ignored.

### Timestamps

Generic `ts` and Logpush `EdgeStartTimestamp` are parsed the same way. Both accept:

- An RFC 3339 string, with or without fractional seconds: `"2026-10-14T15:06:07Z"`, `"2026-10-14T15:06:07.123+02:00"`.
- A unix number in seconds, milliseconds, microseconds or nanoseconds. Specter tells them apart by magnitude:
  below 1e11 is seconds, below 1e14 milliseconds, below 1e17 microseconds, otherwise nanoseconds. Fractions are allowed.

Logpush sends nanoseconds when the job uses `timestamp_format=unixnano`. A generic line without a usable `ts`
is unparsable. A Logpush record without one is still counted, at its arrival time.

Arcs play at their real timestamp. A timestamp more than 10 minutes old or more than 1 minute in the future is
played on arrival instead.

### Outcomes

Each request gets one color, first match wins. The outcome names are the labels shown on the map:

| Outcome | Rule |
| --- | --- |
| Blocked at edge | `blocked` is `true` |
| Edge error | `status` 500 to 599 and `origin_status` is `0` |
| 5xx | `status` 500 to 599 |
| 4xx | `status` 400 to 499. A 6xx (SIP global failure such as 603 Decline) counts here too: it is the callee's answer. |
| OK | anything else |

### Locations

- `lat`/`lon` must be within range. Exactly `0, 0` is treated as unknown.
  Requests without a usable location are counted but not drawn.
- Locations are rounded to 0.1 degree (about 11 km) before they are kept or sent to browsers.
- Most sources do not log a location. Look it up from the client IP with a GeoIP database before sending.
  Vector can do this (see below). Do not send the IP itself: Specter has no field for it.

### Edge location codes

`colo` is an IATA-style airport code, case-insensitive (Cloudflare's `EdgeColoCode` uses these). Specter keeps
codes of 2 to 4 characters from A-Z and 0-9 and drops anything else.
The browser looks it up in [web/colos.json](../web/colos.json), which maps the codes of large and medium airports
to coordinates. A code found there routes the arc client -> edge location -> origin.
A missing or unknown code draws the arc straight from the client to the origin.

For a CDN that names edge locations differently, map its names to the nearest airport code in your pipeline.

## Sending data

```sh
export SPECTER_INGEST_TOKEN=...   # same value as the server

cat > batch.ndjson <<'EOF'
{"ts": "2026-10-14T15:06:07.123Z", "host": "api.example.com", "path": "/v1/users/42", "method": "GET", "status": 200, "lat": 51.5, "lon": -0.12, "colo": "LHR", "asn": 2856}
{"ts": 1791990367123, "host": "api.example.com", "path": "/v1/orders", "method": "POST", "status": 502, "origin_status": 0, "lat": 40.7, "lon": -74.0, "colo": "EWR"}
{"ts": 1791990367, "host": "www.example.com", "status": 403, "lat": -23.5, "lon": -46.6, "blocked": true}
EOF

curl -sS -X POST "http://localhost:8080/ingest?format=generic" \
  -H "Authorization: Bearer $SPECTER_INGEST_TOKEN" \
  -H "Content-Type: application/x-ndjson" \
  --data-binary @batch.ndjson -w '%{http_code}\n'
```

Replace the timestamps with current ones, or the arcs play on arrival. Gzip works too:

```sh
gzip -c batch.ndjson | curl -sS -X POST "http://localhost:8080/ingest?format=generic" \
  -H "Authorization: Bearer $SPECTER_INGEST_TOKEN" --data-binary @- -w '%{http_code}\n'
```

Against a local trial started with `make run` (no token), the `Authorization` header is ignored.

For fake Cloudflare Logpush records, use the sample sender. It sends `Authorization: Bearer $SPECTER_INGEST_TOKEN`
when that variable is set:

```sh
go run ./scripts/send-sample http://localhost:8080/ingest 500
```

### Responses

| Status | Meaning |
| --- | --- |
| 204 | Batch accepted. |
| 200 `ok` | Every line parsed, but none matched an API rule (also the answer to an empty body). |
| 400 `unknown format` | `format` is not empty, `generic` or `otlp`. |
| 400 `no parsable records` | No line matched an API rule and at least one line failed to parse. Usually a format problem. |
| 400 `bad body` | The body could not be read, for example broken gzip, before any record was counted. |
| 401 `unauthorized` | The bearer token is missing or matches no token in `SPECTER_INGEST_TOKEN`. |
| 413 `too large` | Over the [ingest size limits](architecture.md#memory-bounds) for the body or one line, before any record was counted. Send smaller batches. |
| 503 `busy` | Two batches are already being processed. Retry shortly; the response says `Retry-After: 1`. |

Some unparsable lines in an otherwise good batch still return 204. Specter logs them as `unparsable ingest lines`.

A batch that breaks after some records were counted (gzip cut off partway, an upload slower than 30 seconds,
or the size limit reached) also returns 204. The records before the break stay on the map and the rest of the
batch is lost: a 4xx would make the sender resend the whole batch and count its first part twice. Specter
logs `ingest batch cut short` and counts it in `specter.ingest.truncated` (see [operations.md](operations.md#logs)).

### Batching

Send a batch every few seconds rather than one request per line. Each batch is drawn as it arrives, and the
map plays each arc at its own timestamp, so short intervals give smoother motion and less lag.
Specter samples at most 500 arcs per batch for browsers. Counters always include every record.
Generic and OTLP batches draw arcs even while [Instant Logs](cloudflare.md#instant-logs) is drawing Cloudflare's,
which only replaces Logpush.

## OpenTelemetry (OTLP/HTTP logs)

An [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) can send log records straight to
`POST /ingest?format=otlp`, one `ExportLogsServiceRequest` per request in the OTLP/HTTP JSON encoding. Each log
record is one request on the map. The collector's exporter defaults to protobuf, which Specter does not accept,
so set `encoding: json`. gRPC is not accepted either. The body may be gzip-compressed (detected from the content).

### Attributes

Specter reads only these attributes. Each value follows the rules of its [generic field](#generic-ndjson-format):

| Attribute | Generic field | Required | Value |
| --- | --- | --- | --- |
| `specter.host` | `host` | yes | string |
| `specter.status` | `status` | yes | int, 100 to 699 |
| `geo.location.lat`, `geo.location.lon` | `lat`, `lon` | yes | double |
| `specter.path` | `path` | no | string |
| `specter.method` | `method` | no | string |
| `specter.origin_status` | `origin_status` | no | int |
| `specter.colo` | `colo` | no | string |
| `specter.asn` | `asn` | no | int |
| `specter.blocked` | `blocked` | no | bool |

Without `specter.host`, `specter.status`, `specter.method` or `specter.path`, Specter uses the OpenTelemetry
semantic conventions `server.address`, `http.response.status_code`, `http.request.method` and `url.path`, so HTTP
server logs that carry those need less mapping.

- Each attribute may be on the log record or on its resource. The record's wins, so put values every record
  shares, such as `specter.host` or a fixed location, on the resource.
- Any `specter.*` attribute, on the record or the resource, wins over a semantic convention.
- A value that does not parse counts as missing, and an empty string too. An int may be an `intValue` (string or
  number), a whole `doubleValue` or a decimal `stringValue`. A coordinate may be a `doubleValue` or an `intValue`;
  `"NaN"` and other values out of range keep the record but leave it undrawn.
- `ts` is the record's `timeUnixNano`, or its `observedTimeUnixNano` when that is missing or 0. A record with
  neither is rejected.
- Everything else, the body, other attributes, trace ids and severity, is skipped. It is never stored or logged.

### OTLP responses

Every response is `Content-Type: application/json`. Errors carry a JSON `google.rpc.Status` with only its
`message`.

| Status | Body | Meaning |
| --- | --- | --- |
| 200 | `{}` | Accepted, also for an empty request and for records that match no API rule. |
| 200 | `{"partialSuccess":{"rejectedLogRecords":"2","errorMessage":"..."}}` | Some records were rejected: a required attribute missing or unparsable, a status outside 100 to 699, or no time. The rest were accepted. The collector logs it and does not resend. |
| 400 | `{"message":"no parsable records"}` | Every record was rejected. |
| 400 | `{"message":"bad body"}` | Not JSON, not shaped like an `ExportLogsServiceRequest`, or broken gzip. |
| 401 | `{"message":"unauthorized"}` | The bearer token is missing or matches no token in `SPECTER_INGEST_TOKEN`. |
| 413 | `{"message":"too large"}` | Over 8 MiB decompressed, or 20 MiB as sent. See [Batch size](#batch-size). |
| 415 | `{"message":"OTLP/HTTP JSON only: set the exporter's encoding to json"}` | `Content-Type` is not `application/json`. |
| 415 | `{"message":"use gzip or no compression"}` | `Content-Encoding` is something else, such as `zstd`. |
| 503 | `{"message":"busy"}` | Two batches are already being processed. With `Retry-After: 1`; the collector retries. |

Rejected records are logged as `unparsable ingest lines` with `format` `otlp`. A request that is valid JSON but
breaks partway, for example a `logRecords` that is not an array, keeps the records before the break like any
[cut-short batch](#responses).

### Batch size

The 8 MiB limit counts the whole decompressed request, including bodies and every attribute, not only the ones
Specter reads. In the collector, clear the body and keep only Specter's attributes: requests get smaller, and
nothing private leaves the collector. With only those attributes a record takes about 650 bytes of JSON, so
batches of 2,000 records stay well under the limit. Cap batches by count with the batch processor's
`send_batch_max_size`.

### Collector config

A pipeline that receives OTLP logs whose records already carry Specter's attributes (or the semantic conventions
above), keeps only those, and sends them to Specter:

```yaml
receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318

processors:
  # Keep only what Specter reads: smaller requests, and nothing private leaves the collector.
  transform/specter:
    error_mode: ignore
    log_statements:
      - context: log
        statements:
          - set(log.body, "")
          - keep_matching_keys(log.attributes, "^(specter\\..+|geo\\.location\\.(lat|lon)|server\\.address|http\\.request\\.method|url\\.path|http\\.response\\.status_code)$")
      - context: resource
        statements:
          - keep_matching_keys(resource.attributes, "^(specter\\..+|geo\\.location\\.(lat|lon)|server\\.address|http\\.request\\.method|url\\.path|http\\.response\\.status_code)$")
  batch/specter:
    timeout: 2s
    send_batch_size: 2000
    send_batch_max_size: 2000

exporters:
  otlp_http/specter:
    logs_endpoint: https://specter.example.com/ingest?format=otlp
    encoding: json
    compression: gzip
    headers:
      Authorization: "Bearer ${env:SPECTER_INGEST_TOKEN}"

service:
  pipelines:
    logs/specter:
      receivers: [otlp]
      processors: [transform/specter, batch/specter]
      exporters: [otlp_http/specter]
```

- Use `logs_endpoint`, not `endpoint`. `endpoint` appends `/v1/logs` to the URL, which turns the query into
  `format=otlp/v1/logs` and gets 400 `unknown format`.
- Set `SPECTER_INGEST_TOKEN` in the collector's environment to one of the server's tokens. The server can hold
  one per sender, separated by commas ([the ingest token](authentication.md#the-ingest-token)).
- Collectors before 0.144.0 call the exporter `otlphttp`; use that name there.
- This config passed `otelcol-contrib validate` with otelcol-contrib 0.166.0. To map your own logs onto the
  attributes, add a `transform` processor before `transform/specter`, with statements such as
  `set(log.attributes["specter.status"], Int(log.attributes["status"]))`.

### Non-HTTP protocols (for example SIP)

Specter draws any request and response protocol whose result is a 3-digit status. For SIP from a SIP proxy:

- `specter.status` is the final response code, such as 200, 486 or 603. A 6xx counts as 4xx
  ([outcomes](#outcomes)).
- When your proxy itself fails and no callee answers, send a 5xx `specter.status` (such as 503) with
  `specter.origin_status` `0`; that counts as an edge error. Other codes with `origin_status` `0` are counted by
  their class.
- `specter.method` is the request method, such as `INVITE`, and `specter.path` can name a route of your own,
  such as `/inbound`.
- `ts` is when you record the result: for SIP, the final response or the end of the call.
- The location is the signalling peer's, from GeoIP or a fixed site, not the caller's.
- Never send Call-IDs, SIP URIs, phone numbers or SDP. Keep them out of the attributes Specter reads, and drop
  them in the collector.

## Other CDNs and load balancers

[Vector](https://vector.dev) reads the logs, looks up the client location, maps fields to the generic format and
posts batches to Specter. Each source config is loaded together with the shared sink in
[examples/vector/specter.yaml](../examples/vector/specter.yaml):

```sh
vector -c examples/vector/specter.yaml -c examples/vector/nginx.yaml
```

[examples/vector](../examples/vector/README.md) explains the environment variables and GeoIP databases, and has
configs for AWS ALB, CloudFront, Fastly, nginx and plain JSON logs.
