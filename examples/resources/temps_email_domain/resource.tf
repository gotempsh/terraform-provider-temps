resource "temps_email_domain" "mail" {
  provider_id = temps_email_provider.smtp.id
  domain      = "mail.example.com"
}

# Publish these records in the zone so Temps can verify the domain.
output "mail_dns_records" {
  value = jsondecode(temps_email_domain.mail.dns_records)
}

# A domain registered for one project, which may send from it once verified.
resource "temps_email_domain" "shop_updates" {
  project_id  = temps_project.shop.id
  provider_id = temps_email_provider.smtp.id
  domain      = "updates.shop.example.com"
}
