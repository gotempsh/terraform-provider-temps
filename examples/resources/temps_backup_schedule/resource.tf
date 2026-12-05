resource "temps_backup_schedule" "nightly" {
  name                = "nightly"
  description         = "Nightly database backups"
  schedule_expression = "0 0 3 * * *" # seconds-first cron: daily at 03:00
  retention_period    = 7
  s3_source_id        = temps_backup_destination.s3.id
  service_ids         = [temps_service.db.id]
  tags                = ["nightly"]
}

# Only the control plane: projects, environment variables, domains and users.
resource "temps_backup_schedule" "control_plane" {
  name                  = "control-plane"
  schedule_expression   = "0 30 2 * * *"
  retention_period      = 30
  service_ids           = []
  include_control_plane = true
}
