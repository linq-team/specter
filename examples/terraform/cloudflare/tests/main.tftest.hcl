# Offline check of the toggles: mock providers, no Cloudflare API calls.
mock_provider "cloudflare" {}
mock_provider "random" {}

variables {
  account_id    = "0123456789abcdef0123456789abcdef"
  zone_id       = "fedcba9876543210fedcba9876543210"
  hostname      = "specter.example.com"
  logpush_hosts = ["api.example.com"]
  ingest_token  = "0123456789abcdef0123456789abcdef"
}

run "bearer_only" {
  command = plan

  assert {
    condition     = nonsensitive(cloudflare_logpush_job.specter.destination_conf) == "https://specter.example.com/ingest?header_Authorization=Bearer%200123456789abcdef0123456789abcdef"
    error_message = "bearer token must be sent as header_Authorization"
  }
  assert {
    condition     = length(cloudflare_zero_trust_access_application.ingest) == 0 && length(cloudflare_zero_trust_tunnel_cloudflared.specter) == 0
    error_message = "optional resources must be off by default"
  }
}

run "bearer_behind_viewer_access" {
  command = plan
  variables {
    viewer_access = { enabled = true, email_domains = ["example.com"] }
  }

  assert {
    condition     = cloudflare_zero_trust_access_policy.ingest[0].decision == "bypass"
    error_message = "/ingest must bypass the viewer Access app so the bearer token reaches Specter"
  }
}

run "service_token_everything_on" {
  variables {
    ingest_token         = null
    ingest_service_token = { enabled = true }
    viewer_access        = { enabled = true, emails = ["someone@example.com"] }
    tunnel               = { enabled = true }
    access_team_name     = "example"
    alert_email          = "oncall@example.com"
  }

  assert {
    condition     = cloudflare_zero_trust_access_policy.ingest[0].decision == "non_identity"
    error_message = "service token mode must admit only the service token"
  }
  assert {
    condition     = strcontains(nonsensitive(cloudflare_logpush_job.specter.destination_conf), "header_CF-Access-Client-Id=")
    error_message = "service token headers missing from destination"
  }
  assert {
    condition     = cloudflare_zero_trust_tunnel_cloudflared_config.specter[0].config.origin_request.access.required
    error_message = "cloudflared must require Access JWTs when every path is Access protected"
  }
}

run "unprotected_ingest_rejected" {
  command = plan
  variables {
    ingest_token = null
  }
  expect_failures = [var.ingest_token]
}

run "null_service_token_without_bearer_rejected" {
  command = plan
  variables {
    ingest_token         = null
    ingest_service_token = null
  }
  expect_failures = [var.ingest_token]
}
