# Vector configs for non-Cloudflare sources

[Vector](https://vector.dev) reads access logs, adds the client location from a GeoIP database and posts them to
`POST /ingest?format=generic` (format in [docs/sources.md](../../docs/sources.md#generic-ndjson-format)).
Events without a location are dropped. Tested with Vector 0.63.0.

Each source config holds the source and transform. [`specter.yaml`](specter.yaml) holds the shared sink; load both.

| Config | Reads | `colo` | GeoIP |
| --- | --- | --- | --- |
| [`alb.yaml`](alb.yaml) | AWS ALB access logs from S3 via SQS | none | yes |
| [`cloudfront.yaml`](cloudfront.yaml) | CloudFront standard logs from S3 via SQS | `x-edge-location` | yes |
| [`fastly.yaml`](fastly.yaml) | Fastly real-time logging over HTTPS | `server.datacenter` | no, Fastly sends it |
| [`nginx.yaml`](nginx.yaml) | nginx access log, JSON or `combined` | none | yes |
| [`json-passthrough.yaml`](json-passthrough.yaml) | Traefik JSON, Envoy, or lines already in Specter's format | if present | unless the line has lat/lon |

## Run

| Variable | Used by | Meaning |
| --- | --- | --- |
| `SPECTER_URL` | all | Specter base URL, for example `https://specter.example.com` (required) |
| `SPECTER_INGEST_TOKEN` | all | Sent as `Authorization: Bearer ...`; must match Specter's `SPECTER_INGEST_TOKEN` |
| `SPECTER_GEOIP_CITY_DB` | all but Fastly | City mmdb, default `/etc/vector/geoip/city.mmdb` |
| `SPECTER_GEOIP_ASN_DB` | all but Fastly | ASN mmdb, default `/etc/vector/geoip/asn.mmdb`. Without one, point it at the City file. |

Vector 0.57+ only expands `${...}` with `VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true`. Otherwise replace
the references with literal values.

```sh
docker run -d --name specter-vector \
  -e VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true \
  -e SPECTER_URL=https://specter.example.com -e SPECTER_INGEST_TOKEN="$SPECTER_INGEST_TOKEN" \
  -e SPECTER_GEOIP_CITY_DB=/var/lib/geoip/city.mmdb -e SPECTER_GEOIP_ASN_DB=/var/lib/geoip/asn.mmdb \
  -v "$PWD/examples/vector:/etc/vector:ro" -v /srv/geoip:/var/lib/geoip:ro \
  -v /var/log/nginx:/var/log/nginx:ro \
  timberio/vector:0.63.0-debian -c /etc/vector/specter.yaml -c /etc/vector/nginx.yaml
```

The GeoIP databases are mounted outside `/etc/vector`: Docker cannot create a mount point inside the
read-only config mount. Verify: `docker logs specter-vector` shows no sink errors and arcs appear on the map.

### GeoIP databases

DB-IP Lite needs no account. It is [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/): credit
"IP geolocation by DB-IP" (https://db-ip.com) where you show the map. Refresh monthly, then restart Vector:

```sh
m=$(date -u +%Y-%m)
curl -fL https://download.db-ip.com/free/dbip-city-lite-$m.mmdb.gz | gunzip > /srv/geoip/city.mmdb
curl -fL https://download.db-ip.com/free/dbip-asn-lite-$m.mmdb.gz | gunzip > /srv/geoip/asn.mmdb
```

MaxMind GeoLite2-City and GeoLite2-ASN work too (free account and license key; keep fresh with `geoipupdate`).

### Tests

Each config has Vector unit tests. They use MaxMind's tiny test databases in [`testdata/`](testdata)
(MIT, from [maxmind/MaxMind-DB](https://github.com/maxmind/MaxMind-DB)). ERROR lines from the drop tests are expected.

```sh
for f in alb cloudfront fastly nginx json-passthrough; do
  docker run --rm -v "$PWD/examples/vector:/etc/vector:ro" \
    -e VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true \
    -e SPECTER_GEOIP_CITY_DB=/etc/vector/testdata/GeoIP2-City-Test.mmdb \
    -e SPECTER_GEOIP_ASN_DB=/etc/vector/testdata/GeoLite2-ASN-Test.mmdb \
    -e SPECTER_URL=http://specter.invalid -e AWS_REGION=us-east-1 -e FASTLY_LOG_TOKEN=test \
    -e ALB_LOGS_SQS_URL=https://sqs.us-east-1.amazonaws.com/123456789012/test \
    -e CLOUDFRONT_LOGS_SQS_URL=https://sqs.us-east-1.amazonaws.com/123456789012/test \
    timberio/vector:0.63.0-debian test /etc/vector/specter.yaml "/etc/vector/$f.yaml"
done
```

Swap `test` for `validate --no-environment` to check a full config without AWS or network access.

## AWS ALB (`alb.yaml`) and CloudFront (`cloudfront.yaml`)

Both read gzipped log files from S3. Vector's `aws_s3` source learns about new files from S3 event notifications
on an SQS queue.

1. Enable [ALB access logs](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/enable-access-logging.html)
   or CloudFront standard logging (legacy format, or v2 to S3 in W3C format with the legacy field order).
2. Create an SQS queue that lets `s3.amazonaws.com` send from the bucket, and an `s3:ObjectCreated:*` notification on
   the log prefix.
3. Run with `AWS_REGION` (of the queue), `ALB_LOGS_SQS_URL` or `CLOUDFRONT_LOGS_SQS_URL`, and AWS credentials from
   the default chain (instance profile, IRSA, EKS Pod Identity or access keys). The credentials need
   `sqs:ReceiveMessage`, `sqs:DeleteMessage`, `sqs:GetQueueAttributes`, `s3:GetObject` on the prefix, and
   `kms:Decrypt` with SSE-KMS.

Logs arrive in files every few minutes, so the map runs that far behind. ALB has no edge location; `blocked` is set
for 403s where `actions_executed` contains `waf`. CloudFront keeps the first 3 letters of `x-edge-location` as
`colo`, and only sends `origin_status: 0` when `x-edge-detailed-result-type` says CloudFront itself failed.

## Fastly (`fastly.yaml`)

Listens on `FASTLY_LISTEN_ADDRESS` (default `0.0.0.0:8687`), path `/fastly`, and requires `FASTLY_LOG_TOKEN`.
Put it behind a TLS proxy and add a Fastly HTTPS logging endpoint:

- URL `https://vector.example.com/fastly`, POST, content type `application/json`, newline delimited
- Custom header `Authorization: Bearer <FASTLY_LOG_TOKEN>`
- Log format (version 2):

```
{"ts":%{time.start.msec}V,"host":"%{json.escape(req.http.host)}V","path":"%{json.escape(req.url.path)}V","method":"%{json.escape(req.method)}V","status":%{resp.status}V,"lat":%{client.geo.latitude}V,"lon":%{client.geo.longitude}V,"colo":"%{server.datacenter}V","asn":%{client.as.number}V}
```

With shielding, add the logging condition `fastly.ff.visits_this_service == 0`. Fastly checks endpoint ownership with
`GET /.well-known/fastly/logging/challenge`, which Vector cannot answer; serve it from the proxy:

```nginx
location = /.well-known/fastly/logging/challenge { return 200 "*\n"; }
location /fastly { proxy_pass http://127.0.0.1:8687; }
```

## nginx (`nginx.yaml`)

Tails `NGINX_ACCESS_LOG` (default `/var/log/nginx/access.log`). The stock `combined` format has no Host or upstream
status (lines get `NGINX_HOST`, default `localhost`), so prefer:

```nginx
log_format specter escape=json '{"msec":$msec,"host":"$host","uri":"$uri","method":"$request_method",'
                               '"status":$status,"upstream_status":"$upstream_status","remote_addr":"$remote_addr"}';
access_log /var/log/nginx/access.log specter;
```

The last code in `$upstream_status` becomes `origin_status`; no upstream becomes 0 (an edge error). Behind a load
balancer, set `set_real_ip_from` and `real_ip_header X-Forwarded-For` so GeoIP sees the client.

## JSON passthrough (`json-passthrough.yaml`)

Tails `JSON_ACCESS_LOG` (default `/var/log/proxy/access.log`), one JSON object per line:

- Traefik: `accessLog: {filePath: /var/log/proxy/access.log, format: json}`. Mapped as is.
- Anything with Specter's field names plus an optional `client_ip`, for example Envoy:

  ```yaml
  access_log:
    - name: envoy.access_loggers.file
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.access_loggers.file.v3.FileAccessLog
        path: /var/log/proxy/access.log
        log_format:
          json_format:
            ts: "%START_TIME%"
            host: "%REQ(:AUTHORITY)%"
            path: "%REQ(:PATH)%"
            method: "%REQ(:METHOD)%"
            status: "%RESPONSE_CODE%"
            client_ip: "%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%"
  ```

GeoIP fills `lat`/`lon`/`asn` from `client_ip` unless the line has `lat` and `lon`. Empty, `-` and null fields are
skipped.
