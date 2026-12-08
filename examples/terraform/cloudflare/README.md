# Cloudflare Terraform for Specter

Creates a Logpush job that streams the zone's `http_requests` to `https://<hostname>/ingest`. Optional pieces, all
off by default:

| Toggle | Creates |
| --- | --- |
| `tunnel.enabled` | Cloudflare Tunnel forwarding to `tunnel.service`, plus a proxied CNAME for `hostname` |
| `viewer_access.enabled` | Access app on `hostname` admitting `email_domains` and `emails` |
| `ingest_service_token.enabled` | Access service token and an Access app on `hostname/ingest` that admits only it |
| `alert_email` | Email when Cloudflare disables the job after repeated delivery failures |

`/ingest` must be protected by `ingest_token` (same value as Specter's `SPECTER_INGEST_TOKEN`), the service token,
or both; see [docs/authentication.md](../../../docs/authentication.md). With viewer Access on and only the bearer
token, `/ingest` gets a bypass Access app so Logpush is not sent to a login page.

The field list in `main.tf` must match the JSON fields of `internal/event.Record`.

## Prerequisites

- Terraform >= 1.16.
- A Cloudflare zone proxying `logpush_hosts`, on a plan with Logpush, and a Zero Trust team if you use Access.
- An API token with the permissions in [docs/cloudflare.md](../../../docs/cloudflare.md#api-token-permissions).
- Specter answering at `https://<hostname>/ingest`: Cloudflare POSTs a test batch when it creates the job and
  fails the apply on anything but 2xx.

## Usage

```sh
cp terraform.tfvars.example terraform.tfvars        # set account_id, zone_id, hostname, logpush_hosts, ...; it enables every optional piece
export CLOUDFLARE_API_TOKEN=...                      # token with the permissions above
export TF_VAR_ingest_token="$SPECTER_INGEST_TOKEN"   # if you use the bearer token
terraform init
```

Without the tunnel, deploy Specter, then `terraform apply`. With `tunnel.enabled`, apply in two steps:

```sh
# 1. Create the tunnel, then run cloudflared with this token (the Helm chart's cloudflared option, or your own).
terraform apply \
  -target=cloudflare_zero_trust_tunnel_cloudflared.specter \
  -target=cloudflare_zero_trust_tunnel_cloudflared_config.specter \
  -target=cloudflare_dns_record.specter \
  -target=data.cloudflare_zero_trust_tunnel_cloudflared_token.specter
terraform output -raw tunnel_token

# 2. Once https://<hostname>/healthz answers, create the rest.
terraform apply
```

Verify: `terraform output logpush_job_id` is set and arcs appear on the map within a few minutes
([why Logpush lags](../../../docs/cloudflare.md#why-the-map-lags-with-logpush-only)).

State is local and holds the ingest token, tunnel token and service token secret. Beyond a trial, add an encrypted
remote backend.

`terraform test` checks the toggles against mock providers, without Cloudflare credentials.

## Rotating secrets

- Bearer token: set Specter's `SPECTER_INGEST_TOKEN` to `<old>,<new>` and restart Specter, set `TF_VAR_ingest_token`
  to the new token and `terraform apply`, then remove the old token from Specter and restart it again. No batch
  gets 401 ([rotation](../../../docs/authentication.md#the-ingest-token)).
- Service token (default lifetime one year): `terraform apply -replace='cloudflare_zero_trust_access_service_token.ingest[0]'`.
