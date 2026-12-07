output "logpush_job_id" {
  description = "Logpush job ID."
  value       = cloudflare_logpush_job.specter.id
}

output "tunnel_id" {
  description = "Cloudflare Tunnel ID, null when the tunnel is disabled."
  value       = one(cloudflare_zero_trust_tunnel_cloudflared.specter[*].id)
}

output "tunnel_token" {
  description = "Token for cloudflared (TUNNEL_TOKEN). Store it in a Kubernetes Secret."
  value       = one(data.cloudflare_zero_trust_tunnel_cloudflared_token.specter[*].token)
  sensitive   = true
}

output "ingest_service_token_client_id" {
  description = "Access service token client ID used by Logpush."
  value       = one(cloudflare_zero_trust_access_service_token.ingest[*].client_id)
  sensitive   = true
}

output "ingest_service_token_client_secret" {
  description = "Access service token client secret used by Logpush."
  value       = one(cloudflare_zero_trust_access_service_token.ingest[*].client_secret)
  sensitive   = true
}

output "viewer_access_aud" {
  description = "Audience tag of the viewer Access app, null when disabled."
  value       = one(cloudflare_zero_trust_access_application.viewer[*].aud)
}
