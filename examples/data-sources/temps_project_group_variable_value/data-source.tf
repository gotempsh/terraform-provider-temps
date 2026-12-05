data "temps_project_group" "web" {
  slug = "web-apps"
}

# The value every environment of the group's projects receives.
data "temps_project_group_variable_value" "region" {
  group_id = data.temps_project_group.web.id
  key      = "REGION"
}

output "region" {
  value     = data.temps_project_group_variable_value.region.value
  sensitive = true
}
