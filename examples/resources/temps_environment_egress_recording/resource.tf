# Record the outbound HTTPS connections of production; redeploy to start.
resource "temps_environment_egress_recording" "production" {
  project_id     = temps_project.web.id
  environment_id = data.temps_environment.production.id
}
