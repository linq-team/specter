locals {
  viewer_access = var.viewer_access.enabled
  service_token = var.ingest_service_token.enabled
  # /ingest needs its own Access app whenever anything Access-protects the hostname.
  ingest_app = local.service_token || local.viewer_access
  # cloudflared can demand an Access JWT only when every path issues one (bypass does not).
  origin_jwt = var.tunnel.enabled && local.viewer_access && local.service_token

  # Must match the JSON fields of internal/event.Record.
  logpush_fields = [
    "ClientRequestHost", "ClientLatitude", "ClientLongitude", "ClientASN",
    "EdgeColoCode", "EdgeResponseStatus", "SecurityAction", "EdgeStartTimestamp",
    "OriginResponseStatus", "SecurityActions", "ClientRequestPath", "ClientRequestMethod",
  ]

  # Logpush turns header_<Name>=<value> URL params into request headers.
  destination_headers = concat(
    var.ingest_token == null ? [] : ["header_Authorization=Bearer%20${urlencode(var.ingest_token)}"],
    local.service_token ? [
      "header_CF-Access-Client-Id=${urlencode(cloudflare_zero_trust_access_service_token.ingest[0].client_id)}",
      "header_CF-Access-Client-Secret=${urlencode(cloudflare_zero_trust_access_service_token.ingest[0].client_secret)}",
    ] : [],
  )
}

resource "cloudflare_logpush_job" "specter" {
  zone_id          = var.zone_id
  name             = var.logpush_job_name
  dataset          = "http_requests"
  enabled          = var.logpush_enabled
  destination_conf = sensitive("https://${var.hostname}/ingest?${join("&", local.destination_headers)}")
  # Cloudflare's minimums for HTTP destinations; smaller values are rejected.
  max_upload_records          = 1000
  max_upload_interval_seconds = 30
  filter                      = jsonencode({ where = { key = "ClientRequestHost", operator = "in", value = var.logpush_hosts } })
  output_options = {
    output_type      = "ndjson"
    field_names      = local.logpush_fields
    timestamp_format = "unixnano"
  }

  # Cloudflare validates the destination on create, so the route to Specter must already serve.
  depends_on = [
    cloudflare_dns_record.specter,
    cloudflare_zero_trust_tunnel_cloudflared_config.specter,
    cloudflare_zero_trust_access_application.ingest,
    cloudflare_zero_trust_access_application.viewer,
  ]
}

# Cloudflare disables a Logpush job after sustained delivery failures and sends this.
resource "cloudflare_notification_policy" "logpush_disabled" {
  count      = var.alert_email == null ? 0 : 1
  account_id = var.account_id
  name       = "${var.logpush_job_name} Logpush job disabled"
  alert_type = "failing_logpush_job_disabled_alert"
  enabled    = true
  mechanisms = { email = [{ id = var.alert_email }] }
}

resource "random_bytes" "tunnel_secret" {
  count  = var.tunnel.enabled ? 1 : 0
  length = 32
}

resource "cloudflare_zero_trust_tunnel_cloudflared" "specter" {
  count         = var.tunnel.enabled ? 1 : 0
  account_id    = var.account_id
  name          = var.tunnel.name
  config_src    = "cloudflare"
  tunnel_secret = random_bytes.tunnel_secret[0].base64
}

data "cloudflare_zero_trust_tunnel_cloudflared_token" "specter" {
  count      = var.tunnel.enabled ? 1 : 0
  account_id = var.account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.specter[0].id
}

resource "cloudflare_zero_trust_tunnel_cloudflared_config" "specter" {
  count      = var.tunnel.enabled ? 1 : 0
  account_id = var.account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.specter[0].id
  config = {
    origin_request = local.origin_jwt ? {
      access = {
        required  = true
        team_name = var.access_team_name
        aud_tag   = [cloudflare_zero_trust_access_application.viewer[0].aud, cloudflare_zero_trust_access_application.ingest[0].aud]
      }
    } : null
    ingress = [
      { hostname = var.hostname, service = var.tunnel.service },
      { service = "http_status:404" },
    ]
  }
}

resource "cloudflare_dns_record" "specter" {
  count   = var.tunnel.enabled ? 1 : 0
  zone_id = var.zone_id
  name    = var.hostname
  type    = "CNAME"
  content = "${cloudflare_zero_trust_tunnel_cloudflared.specter[0].id}.cfargotunnel.com"
  proxied = true
  ttl     = 1
  comment = "Specter via Cloudflare Tunnel"
}

resource "cloudflare_zero_trust_access_policy" "viewers" {
  count      = local.viewer_access ? 1 : 0
  account_id = var.account_id
  name       = "specter-viewers"
  decision   = "allow"
  include = concat(
    [for d in var.viewer_access.email_domains : { email_domain = { domain = d } }],
    [for e in var.viewer_access.emails : { email = { email = e } }],
  )
}

resource "cloudflare_zero_trust_access_application" "viewer" {
  count            = local.viewer_access ? 1 : 0
  account_id       = var.account_id
  name             = "Specter"
  type             = "self_hosted"
  domain           = var.hostname
  destinations     = [{ type = "public", uri = var.hostname }]
  session_duration = var.viewer_access.session_duration
  policies         = [{ id = cloudflare_zero_trust_access_policy.viewers[0].id, precedence = 1 }]
}

resource "cloudflare_zero_trust_access_service_token" "ingest" {
  count      = local.service_token ? 1 : 0
  account_id = var.account_id
  name       = "specter-logpush"
  duration   = var.ingest_service_token.duration
}

# Service token mode admits only that token; bearer mode bypasses Access and Specter checks the token.
resource "cloudflare_zero_trust_access_policy" "ingest" {
  count      = local.ingest_app ? 1 : 0
  account_id = var.account_id
  name       = "specter-ingest"
  decision   = local.service_token ? "non_identity" : "bypass"
  include = local.service_token ? [
    { service_token = { token_id = cloudflare_zero_trust_access_service_token.ingest[0].id } },
  ] : [{ everyone = {} }]
}

resource "cloudflare_zero_trust_access_application" "ingest" {
  count            = local.ingest_app ? 1 : 0
  account_id       = var.account_id
  name             = "Specter ingest"
  type             = "self_hosted"
  domain           = "${var.hostname}/ingest"
  destinations     = [{ type = "public", uri = "${var.hostname}/ingest" }]
  session_duration = "15m"
  policies         = [{ id = cloudflare_zero_trust_access_policy.ingest[0].id, precedence = 1 }]
}
