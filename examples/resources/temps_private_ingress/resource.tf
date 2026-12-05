# Serve private addresses to the tailnet only.
resource "temps_private_ingress" "this" {
  listen = "tailscale"
}
