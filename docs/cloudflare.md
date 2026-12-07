# Cloudflare setup

Specter reads Cloudflare traffic two ways:

- Logpush pushes `http_requests` batches to `POST /ingest`. Required. Feeds arcs, counters, hot routes and cards.
- Instant Logs is a live stream Specter opens itself. Optional. Cuts how far arcs lag, from
  [minutes](#why-the-map-lags-with-logpush-only) down to 5 to 10 seconds.

A Cloudflare Tunnel can also serve the map, at `https://specter.example.com` in these examples, with no public
IP. If Specter is not reachable from the internet yet, start with [Cloudflare Tunnel](#cloudflare-tunnel).

## Plan availability

- Logpush, including the `http_requests` dataset, is listed for Free, Pro, Business and Enterprise.
  Self-service on Free, Pro and Business, with 25 GB per account per month included, then per GB.
  Enterprise works through your account team. Older Cloudflare material describes Logpush as
  Enterprise-only, so check your account's current terms.
- Instant Logs needs Business or Enterprise.

Sources: [Logpush availability](https://developers.cloudflare.com/logs/logpush/#availability),
[Logpush pricing](https://developers.cloudflare.com/logs/logpush/pricing/),
[Instant Logs availability](https://developers.cloudflare.com/logs/instant-logs/#availability).

Logpush is metered on uncompressed bytes. Specter asks for 12 fields: the fake records `make sample` sends
average 375 bytes each uncompressed, and longer paths add to that. Multiply your monthly requests by about that
size for a first estimate, then check it against a day of your job's output.

## Before you start

1. Deploy Specter so it is reachable over HTTPS, for example at `https://specter.example.com`.
   Cloudflare validates the destination when the job is created, so Specter must already answer.
2. Set an [ingest token](authentication.md#the-ingest-token), and optionally protect `/ingest` with a Cloudflare Access service token too.
3. Put the hosts you want on the map in `apis` in your [config](configuration.md).

## API token permissions

Create a Cloudflare API token with only what the features you use need. Names are as shown in the dashboard
token editor. The [permissions reference](https://developers.cloudflare.com/fundamentals/api/reference/permissions/)
lists the API names, where "Edit" appears as "Write".

| Feature | Scope | Permission | Docs |
| --- | --- | --- | --- |
| Logpush job (always) | Zone | Logs: Edit | [Logs permissions](https://developers.cloudflare.com/logs/logpush/permissions/) |
| Tunnel and its config | Account | Cloudflare Tunnel: Edit | [Create a tunnel (API)](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/get-started/create-remote-tunnel-api/) |
| CNAME record for the tunnel | Zone | DNS: Edit | same page |
| Access apps and policies | Account | Access: Apps and Policies: Edit | [permissions reference](https://developers.cloudflare.com/fundamentals/api/reference/permissions/) |
| Access service token for `/ingest` | Account | Access: Service Tokens: Edit | [Service tokens](https://developers.cloudflare.com/cloudflare-one/access-controls/service-credentials/service-tokens/) |
| Logpush failure email | Account | Notifications: Edit | [permissions reference](https://developers.cloudflare.com/fundamentals/api/reference/permissions/) |

All Logpush API calls need Logs: Edit. Use a zone-scoped token for zone datasets such as `http_requests`.
This token is for setup: Terraform or your own API calls. Specter itself only needs the separate, read-only [Instant Logs token](#instant-logs).

## Cloudflare Tunnel

A tunnel lets Cloudflare reach Specter with no Ingress and no public IP: `cloudflared` runs next to Specter
and connects outbound. The Helm chart runs it when `cloudflared.enabled` is true. It needs a tunnel token, from the
[Terraform module](../examples/terraform/cloudflare/README.md) (output `tunnel_token`) or the dashboard.

Put the token in a Secret with key `TUNNEL_TOKEN` and name it in `cloudflared.existingSecret` (required).

In the dashboard: create a tunnel in Zero Trust > Networks > Tunnels, give it a public hostname whose service
is `http://specter.specter.svc.cluster.local:8080` (`<fullname>.<namespace>`), and copy its token. Then:

```sh
kubectl -n specter create secret generic specter-cloudflared --from-literal=TUNNEL_TOKEN=<tunnel token>
```

```yaml
cloudflared:
  enabled: true
  existingSecret: specter-cloudflared
```

Set up Access yourself, or let the [Terraform module](../examples/terraform/cloudflare/README.md) create the
tunnel and Access apps. `cloudflared` runs 2 replicas spread over zones by default,
and can autoscale with an HPA or KEDA (see the [chart README](../helm/specter/README.md#scaling-scheduling-and-karpenter)).

## Logpush job

### Option A: Terraform (recommended)

[examples/terraform/cloudflare](../examples/terraform/cloudflare/README.md) creates the Logpush job and,
optionally, a Cloudflare Tunnel, Access apps for viewers and `/ingest`, and an email when Cloudflare disables the job.
Its [usage steps](../examples/terraform/cloudflare/README.md#usage) cover the token, the variables and the
two-step apply needed with the tunnel.

### Option B: Cloudflare API

The job must use exactly these settings:

| Setting | Value |
| --- | --- |
| Dataset | `http_requests` |
| Output type | `ndjson` |
| Timestamp format | `unixnano` |
| Fields | `ClientRequestHost`, `ClientLatitude`, `ClientLongitude`, `ClientASN`, `EdgeColoCode`, `EdgeResponseStatus`, `SecurityAction`, `EdgeStartTimestamp`, `OriginResponseStatus`, `SecurityActions`, `ClientRequestPath`, `ClientRequestMethod` |
| Batch limits | `max_upload_records` 1000 and `max_upload_interval_seconds` 30, the lowest values Cloudflare accepts ([API reference](https://developers.cloudflare.com/api/resources/logpush/subresources/jobs/methods/create/)) |
| Destination | `https://specter.example.com/ingest?header_Authorization=Bearer%20<token>` |
| Filter (optional) | `ClientRequestHost` in your hosts, to avoid paying for traffic Specter ignores |

Logpush turns each `header_<Name>=<value>` URL parameter into a request header. URL-encode the value:
the space after `Bearer` becomes `%20`.

```sh
export CLOUDFLARE_API_TOKEN=...   # Zone > Logs: Edit
export ZONE_ID=...
export SPECTER_INGEST_TOKEN=...   # same value as the server

curl -sS -X POST "https://api.cloudflare.com/client/v4/zones/$ZONE_ID/logpush/jobs" \
  -H "Authorization: Bearer $CLOUDFLARE_API_TOKEN" \
  -H "Content-Type: application/json" \
  --data @- <<EOF
{
  "name": "specter",
  "dataset": "http_requests",
  "enabled": true,
  "destination_conf": "https://specter.example.com/ingest?header_Authorization=Bearer%20$SPECTER_INGEST_TOKEN",
  "max_upload_records": 1000,
  "max_upload_interval_seconds": 30,
  "filter": "{\"where\":{\"key\":\"ClientRequestHost\",\"operator\":\"in\",\"value\":[\"api.example.com\",\"www.example.com\"]}}",
  "output_options": {
    "output_type": "ndjson",
    "timestamp_format": "unixnano",
    "field_names": ["ClientRequestHost", "ClientLatitude", "ClientLongitude", "ClientASN",
      "EdgeColoCode", "EdgeResponseStatus", "SecurityAction", "EdgeStartTimestamp",
      "OriginResponseStatus", "SecurityActions", "ClientRequestPath", "ClientRequestMethod"]
  }
}
EOF
```

If you protect `/ingest` with an Access service token instead, add
`header_CF-Access-Client-Id=<id>&header_CF-Access-Client-Secret=<secret>` to the destination.

### Option C: dashboard

In the Cloudflare dashboard, open your zone, then **Analytics & Logs > Logpush**, and create a job with an
**HTTP** destination. Use the destination URL, fields and timestamp format from the table above.
If the dashboard does not offer a setting, use Option A or B.

Check the job afterwards:

```sh
curl -s -H "Authorization: Bearer $CLOUDFLARE_API_TOKEN" \
  "https://api.cloudflare.com/client/v4/zones/$ZONE_ID/logpush/jobs" |
  jq '.result[] | select(.name=="specter") | {enabled, last_complete, last_error, error_message}'
```

### Destination validation

- HTTP destinations need no ownership challenge. When a job is created or its destination changes,
  Cloudflare POSTs a small gzipped test file (`{"content":"tests"}`) to `/ingest` and fails unless it gets a 2xx.
  Specter answers it with a 2xx. If the token is wrong, it returns 401 and the job is not created.
  See [HTTP destination docs](https://developers.cloudflare.com/logs/logpush/logpush-job/enable-destinations/http/).
- Cloudflare disables a job after sustained delivery failures. A disabled job stays disabled until you re-enable it.
  Logpush cannot backfill: logs produced while the job is disabled are lost.
  The Terraform module's `alert_email` sends you an email when this happens.

### Why the map lags with Logpush only

Logpush sends a batch when it reaches 1000 records or 30 seconds have passed, whichever comes first.
Cloudflare adds its own processing delay on top, so records can arrive up to about 2.5 minutes late.
Specter cannot shorten this: it replays each request at its real timestamp plus the largest recent lateness,
so arcs move at the real pace. The status line shows the current delay, for example "live, data ~95s
behind". For arcs seconds behind, add [Instant Logs](#instant-logs).

## Instant Logs

Instant Logs streams requests within about 5 to 10 seconds of when they happen. Specter opens and maintains the session itself.

1. Create a Cloudflare API token with **Zone > Logs > Read**, scoped to the one zone. Nothing else.
   See [Instant Logs](https://developers.cloudflare.com/logs/instant-logs/).
2. Give it to Specter:

   ```sh
   CLOUDFLARE_INSTANT_LOGS_TOKEN=<token>
   CLOUDFLARE_ZONE_ID=<zone id>
   ```

   With Helm, put `CLOUDFLARE_INSTANT_LOGS_TOKEN` in the Secret named by `existingSecret` and set `instantLogs.zoneId`.
3. Restart Specter and check the logs for `instant logs session open`.

How it behaves:

- Specter subscribes to the hosts in your `apis` rules. If any rule uses `"*"`, it subscribes to every host in the zone.
- While Instant Logs delivers, it draws the arcs. Logpush keeps feeding counters, hot routes and cards, so keep the Logpush job.
- If no Instant Logs record arrives for 15 seconds, Logpush draws the arcs again. No action needed.
- Sessions end after about an hour. Specter reopens them immediately. After a failure it retries with backoff from 5 seconds up to 5 minutes.
- Records more than 20 seconds late are not drawn (Logpush still counts them).

Cloudflare allows one Instant Logs session per zone at a time, so while Specter runs, other tools cannot hold
one. Opening Instant Logs in the dashboard can take the session away, and Specter falls back to Logpush until it
gets the session back. For the same reason Specter runs as [one replica](operations.md#scaling).
