resource "temps_dns_provider" "cloudflare" {
  name          = "Cloudflare"
  provider_type = "cloudflare"
  credentials   = jsonencode({ api_token = var.cloudflare_token })
}

# A PowerDNS Authoritative Server reached over its HTTP API.
resource "temps_dns_provider" "powerdns" {
  name          = "PowerDNS"
  provider_type = "powerdns"
  credentials = jsonencode({
    api_url   = "http://pdns.internal:8081"
    api_key   = var.powerdns_api_key
    server_id = "localhost"
  })
}
