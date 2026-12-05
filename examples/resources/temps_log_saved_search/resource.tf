resource "temps_log_saved_search" "server_errors" {
  project_id  = temps_project.web.id
  name        = "Server errors"
  description = "Errors and 5xx answers in production"
  query = jsonencode({
    levels = ["ERROR"]
    envs   = ["production"]
    attrs  = ["http.status_code>499"]
  })
  time_range = "24h"
  pinned     = true
}

# Alert when the search matches more than 50 lines in five minutes.
resource "temps_otel_alert_rule" "server_errors" {
  project_id        = temps_project.web.id
  name              = "Too many server errors"
  source            = jsonencode({ kind = "logs", saved_search_id = temps_log_saved_search.server_errors.saved_search_id })
  aggregation       = "count"
  detection_config  = jsonencode({ kind = "static", comparator = "gt", threshold = 50 })
  window_secs       = 300
  for_duration_secs = 60
  severity          = "critical"
}
