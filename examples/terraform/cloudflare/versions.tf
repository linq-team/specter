terraform {
  required_version = ">= 1.16"
  required_providers {
    cloudflare = { source = "cloudflare/cloudflare", version = "~> 5.30" }
    random     = { source = "hashicorp/random", version = "~> 3.9" }
  }
}
