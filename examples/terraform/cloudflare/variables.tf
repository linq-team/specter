variable "account_id" {
  type        = string
  description = "Cloudflare account ID (tunnel, Access and notification resources live here)."

  validation {
    condition     = can(regex("^[0-9a-f]{32}$", var.account_id))
    error_message = "account_id must be a 32 character hex Cloudflare account ID."
  }
}

variable "zone_id" {
  type        = string
  description = "Cloudflare zone ID whose http_requests logs feed Specter, and where the DNS record goes."

  validation {
    condition     = can(regex("^[0-9a-f]{32}$", var.zone_id))
    error_message = "zone_id must be a 32 character hex Cloudflare zone ID."
  }
}

variable "hostname" {
  type        = string
  description = "Public hostname Specter is served on, for example specter.example.com. Logpush posts to https://<hostname>/ingest."

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]*[a-z0-9])?\\.)+[a-z]{2,}$", var.hostname))
    error_message = "hostname must be a bare lowercase DNS name, without scheme or path."
  }
}

variable "logpush_hosts" {
  type        = list(string)
  description = "Request hosts to ship (Logpush filter on ClientRequestHost). Keep in sync with the hosts in Specter's apis config."

  validation {
    condition     = length(var.logpush_hosts) > 0 && alltrue([for h in var.logpush_hosts : h == lower(h) && !strcontains(h, "*")])
    error_message = "logpush_hosts needs at least one lowercase hostname; wildcards are not supported by the Logpush filter."
  }
}

variable "logpush_job_name" {
  type        = string
  description = "Logpush job name (letters, digits, dash, dot and underscore only)."
  default     = "specter"

  validation {
    condition     = can(regex("^[a-zA-Z0-9._-]{1,512}$", var.logpush_job_name))
    error_message = "logpush_job_name may only contain letters, digits, '.', '_' and '-'."
  }
}

variable "logpush_enabled" {
  type        = bool
  description = "Whether the Logpush job is enabled."
  default     = true
}

variable "ingest_token" {
  type        = string
  description = "Value of SPECTER_INGEST_TOKEN. Sent by Logpush as 'Authorization: Bearer <token>'. Null to skip the header."
  default     = null
  sensitive   = true

  validation {
    condition     = var.ingest_token == null || length(coalesce(var.ingest_token, "x")) >= 32
    error_message = "ingest_token must be at least 32 characters (for example: openssl rand -hex 32)."
  }

  validation {
    condition     = var.ingest_token != null || var.ingest_service_token.enabled
    error_message = "Protect /ingest: set ingest_token, enable ingest_service_token, or both."
  }
}

variable "ingest_service_token" {
  type = object({
    enabled  = optional(bool, false)
    duration = optional(string, "8760h")
  })
  description = "Put /ingest behind a Cloudflare Access app that admits only a Logpush service token. Alternative (or addition) to ingest_token."
  default     = {}
  # Null falls back to {} so the ingest_token check above still rejects an open /ingest.
  nullable = false

  validation {
    condition     = can(regex("^(forever|([0-9]+(ns|us|µs|ms|s|m|h))+)$", var.ingest_service_token.duration))
    error_message = "ingest_service_token.duration must be a Go duration such as 8760h, or forever."
  }
}

variable "viewer_access" {
  type = object({
    enabled          = optional(bool, false)
    email_domains    = optional(list(string), [])
    emails           = optional(list(string), [])
    session_duration = optional(string, "24h")
  })
  description = "Cloudflare Access app in front of the map. Viewers are allowed by email domain or exact email, through whatever IdP the Zero Trust org uses."
  default     = {}

  validation {
    condition     = !var.viewer_access.enabled || length(var.viewer_access.email_domains) + length(var.viewer_access.emails) > 0
    error_message = "viewer_access needs at least one email domain or email when enabled."
  }
}

variable "tunnel" {
  type = object({
    enabled = optional(bool, false)
    name    = optional(string, "specter")
    service = optional(string, "http://specter.specter.svc.cluster.local:8080")
  })
  description = "Remotely managed Cloudflare Tunnel plus a proxied CNAME for hostname. service is the in-cluster URL cloudflared forwards to."
  default     = {}

  validation {
    condition     = can(regex("^https?://", var.tunnel.service))
    error_message = "tunnel.service must be an http:// or https:// URL."
  }
}

variable "access_team_name" {
  type        = string
  description = "Zero Trust team name (<team>.cloudflareaccess.com). Required when tunnel, viewer_access and ingest_service_token are all enabled, so cloudflared can verify Access JWTs."
  default     = null

  validation {
    condition     = var.access_team_name != null || !(var.tunnel.enabled && var.viewer_access.enabled && var.ingest_service_token.enabled)
    error_message = "access_team_name is required when tunnel, viewer_access and ingest_service_token are all enabled."
  }
}

variable "alert_email" {
  type        = string
  description = "Email that Cloudflare notifies when it disables the Logpush job after failures. Null to skip."
  default     = null

  validation {
    condition     = var.alert_email == null || can(regex("^[^@\\s]+@[^@\\s]+$", coalesce(var.alert_email, "a@b")))
    error_message = "alert_email must be an email address."
  }
}
