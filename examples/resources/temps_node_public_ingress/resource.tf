resource "temps_node_public_ingress" "edge" {
  node_id = 3
  enabled = true
  # Keep serving for a day from the last snapshot when the control plane is unreachable.
  lease_secs = 86400
}
