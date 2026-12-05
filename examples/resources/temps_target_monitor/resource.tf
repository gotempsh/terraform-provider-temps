# An HTTPS endpoint outside Temps, checked from the control plane and worker nodes.
resource "temps_target_monitor" "api" {
  project_id = temps_project.web.id
  name       = "Partner API"
  target     = "https://api.partner.example.com/health"
  check = jsonencode({
    kind            = "http"
    expected_status = ["2xx"]
    keyword         = { contains = "ok" }
  })
  request = jsonencode({
    headers = [{ name = "Authorization", value = "Bearer ${var.partner_token}" }]
  })
  check_interval_seconds = 60
  probe_from_nodes       = true
}

# A certificate that should not expire unnoticed.
resource "temps_target_monitor" "tls" {
  project_id = temps_project.web.id
  name       = "Mail TLS"
  target     = "mail.example.com:465"
  check      = jsonencode({ kind = "tls", warn_days = 21 })
}
