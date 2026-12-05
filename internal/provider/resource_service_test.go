// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const serviceAddr = "temps_service.db"

func serviceConfig(h *harness, name, maxConns string, protected bool) string {
	return h.config(`
resource "temps_service" "db" {
  name         = %q
  service_type = "postgres"
  parameters = {
    database        = "app"
    username        = "app"
    max_connections = %q
  }
  deletion_protection = %t
}`, name, maxConns, protected)
}

func serviceSteps(h *harness) []resource.TestStep {
	name := h.name("db")
	return []resource.TestStep{
		{
			Config:           serviceConfig(h, name, "50", false),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(serviceAddr, "status", "running"),
				resource.TestCheckResourceAttr(serviceAddr, "topology", "standalone"),
				resource.TestCheckResourceAttrSet(serviceAddr, "docker_image"),
				resource.TestCheckResourceAttr(serviceAddr, "parameters.max_connections", "50"),
			),
		},
		{
			ResourceName: serviceAddr, ImportState: true, ImportStateVerify: true,
			// Parameters are not importable (sensitive ones are masked); the
			// protection flag and timeouts are provider-side settings.
			ImportStateVerifyIgnore: []string{"parameters", "deletion_protection", "timeouts"},
		},
		{
			Config:           serviceConfig(h, name, "80", false),
			ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionUpdate),
			Check:            resource.TestCheckResourceAttr(serviceAddr, "parameters.max_connections", "80"),
		},
		{
			Config:           serviceConfig(h, name+"-2", "80", false),
			ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionReplace),
			Check:            resource.TestCheckResourceAttr(serviceAddr, "name", name+"-2"),
		},
	}
}

func (h *harness) serviceDestroyed() resource.TestCheckFunc {
	return h.destroyed("temps_service", func(rs *terraform.ResourceState) error {
		_, err := h.client.GetService(context.Background(), mustID(rs.Primary.ID))
		return err
	})
}

func TestUnitService(t *testing.T) {
	h := unitHarness(t)
	h.run(serviceSteps(h), h.serviceDestroyed())
}

func TestAccService(t *testing.T) {
	h := accHarness(t)
	h.run(serviceSteps(h), h.serviceDestroyed())
}

func TestUnitServiceDeletionProtection(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{
		{
			Config: serviceConfig(h, "db", "50", true),
			Check:  resource.TestCheckResourceAttr(serviceAddr, "deletion_protection", "true"),
		},
		{
			Config: serviceConfig(h, "db", "50", true), Destroy: true,
			ExpectError: regexp.MustCompile(`(?s)protected against deletion.*Set deletion_protection = false`),
		},
		{Config: serviceConfig(h, "db", "50", false)},
	}, h.serviceDestroyed())
}

func TestUnitServiceParameterTypes(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config:      serviceConfig(h, "db", "many", false),
		ExpectError: regexp.MustCompile(`parameter "max_connections" must be an integer, got "many"`),
	}}, nil)
}

func TestUnitServiceUnknownParameter(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config: h.config(`
resource "temps_service" "db" {
  name                = "db"
  service_type        = "postgres"
  parameters          = { database = "app", colour = "blue" }
  deletion_protection = false
}`),
		ExpectError: regexp.MustCompile(`parameter "colour" is not supported by this service type`),
	}}, nil)
}

// The server masks the password; a configured password must not cause drift.
func TestUnitServiceMaskedPasswordNoDrift(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config: h.config(`
resource "temps_service" "db" {
  name                = "db"
  service_type        = "postgres"
  parameters          = { password = "configured-secret", database = "app" }
  deletion_protection = false
}`),
		ConfigPlanChecks: emptyPlanAfterApply(),
		Check:            resource.TestCheckResourceAttr(serviceAddr, "parameters.password", "configured-secret"),
	}}, nil)
}

// database cannot change after creation, so changing it replaces the service.
func TestUnitServiceReadOnlyParameterReplaces(t *testing.T) {
	h := unitHarness(t)
	cfg := func(db string) string {
		return h.config(`
resource "temps_service" "db" {
  name                = "db"
  service_type        = "postgres"
  parameters          = { database = %q, max_connections = "50" }
  deletion_protection = false
}`, db)
	}
	h.run([]resource.TestStep{
		{Config: cfg("app")},
		{Config: cfg("other"), ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionReplace)},
	}, nil)
}

func TestUnitServiceUpgradeImage(t *testing.T) {
	h := unitHarness(t)
	cfg := func(image string) string {
		return h.config(`
resource "temps_service" "db" {
  name                = "db"
  service_type        = "postgres"
  parameters          = { database = "app" }
  docker_image        = %q
  deletion_protection = false
}`, image)
	}
	h.run([]resource.TestStep{
		{Config: cfg("postgres:17"), Check: resource.TestCheckResourceAttr(serviceAddr, "docker_image", "postgres:17")},
		{
			Config: cfg("postgres:18"), ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionUpdate),
			Check: resource.TestCheckResourceAttr(serviceAddr, "docker_image", "postgres:18"),
		},
	}, nil)
}

const linkAddr = "temps_service_link.web_db"

func serviceLinkConfig(h *harness, mode string) string {
	return h.config(h.projectConfig("link")+`
resource "temps_service" "db" {
  name                = %q
  service_type        = "postgres"
  parameters          = { database = "app", username = "app" }
  deletion_protection = false
}

resource "temps_service_link" "web_db" {
  service_id                 = temps_service.db.id
  project_id                 = temps_project.parent.id
  database_provisioning_mode = %q
}

data "temps_service" "by_name" {
  name       = temps_service.db.name
  depends_on = [temps_service.db]
}

data "temps_service_types" "all" {}

data "temps_service_connection" "web_db" {
  service_id = temps_service_link.web_db.service_id
  project_id = temps_service_link.web_db.project_id
}

data "temps_project" "by_slug" {
  slug = temps_project.parent.slug
}`, h.name("linkdb"), mode)
}

func serviceLinkSteps(h *harness) []resource.TestStep {
	return []resource.TestStep{
		{
			Config:           serviceLinkConfig(h, "project"),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(linkAddr, "database_provisioning_mode", "project"),
				resource.TestCheckResourceAttrPair("data.temps_service.by_name", "id", serviceAddr, "id"),
				resource.TestCheckResourceAttr("data.temps_service.by_name", "service_type", "postgres"),
				resource.TestCheckTypeSetElemAttr("data.temps_service_types.all", "types.*", "postgres"),
				resource.TestCheckResourceAttrSet("data.temps_service_connection.web_db", "variables.POSTGRES_HOST"),
				resource.TestCheckResourceAttrSet("data.temps_service_connection.web_db", "variables.POSTGRES_PASSWORD"),
				resource.TestCheckResourceAttrPair("data.temps_project.by_slug", "id", "temps_project.parent", "id"),
			),
		},
		{
			ResourceName: linkAddr, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: stateID(linkAddr, "service_id", "project_id"),
		},
		{
			// Links have no in-place updates: every change replaces them.
			Config:           serviceLinkConfig(h, "project_environment"),
			ConfigPlanChecks: expectAction(linkAddr, plancheck.ResourceActionReplace),
			Check:            resource.TestCheckResourceAttr(linkAddr, "database_provisioning_mode", "project_environment"),
		},
	}
}

func (h *harness) serviceLinkDestroyed() resource.TestCheckFunc {
	return h.destroyed("temps_service_link", func(rs *terraform.ResourceState) error {
		_, err := h.client.GetServiceLink(context.Background(), mustID(rs.Primary.Attributes["service_id"]), mustID(rs.Primary.Attributes["project_id"]))
		return err
	})
}

func TestUnitServiceLink(t *testing.T) {
	h := unitHarness(t)
	h.run(serviceLinkSteps(h), h.serviceLinkDestroyed())
}

func TestAccServiceLink(t *testing.T) {
	h := accHarness(t)
	h.run(serviceLinkSteps(h), h.serviceLinkDestroyed())
}

func TestUnitServiceFailedProvisioning(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config:      serviceConfig(h, "db-broken", "50", false),
		ExpectError: regexp.MustCompile(`(?s)did not become ready.*is failed: container exited with code 1`),
	}}, nil)
}

func TestUnitServiceCreateTimeout(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config: h.config(`
resource "temps_service" "db" {
  name                = "db-stuck"
  service_type        = "postgres"
  parameters          = { database = "app" }
  deletion_protection = false
  timeouts {
    create = "1s"
  }
}`),
		ExpectError: regexp.MustCompile(`(?s)timed out waiting for temps_service "db-stuck" \(id \d+\) to\s+become\s+running;\s+last\s+status\s+"pending"`),
	}}, nil)
}

func serviceEnvConfig(h *harness, name, env string) string {
	return h.config(`
resource "temps_service" "db" {
  name                = %q
  service_type        = "postgres"
  parameters          = { database = "app", username = "app" }
  deletion_protection = false
  %s
}`, name, env)
}

// Container environment overrides are set, changed, read back and removed
// in place; masked secret values do not drift.
func serviceEnvSteps(h *harness) []resource.TestStep {
	name := h.name("envdb")
	var id string
	return []resource.TestStep{
		{
			Config:           serviceEnvConfig(h, name, `env = { TZ = "Europe/Madrid", APP_TOKEN = "s-1" }`),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(serviceAddr, &id),
				resource.TestCheckResourceAttr(serviceAddr, "env.%", "2"),
				resource.TestCheckResourceAttr(serviceAddr, "env.TZ", "Europe/Madrid"),
				resource.TestCheckResourceAttr(serviceAddr, "env.APP_TOKEN", "s-1"),
			),
		},
		{
			Config:           serviceEnvConfig(h, name, `env = { TZ = "UTC", EXTRA_FLAG = "on" }`),
			ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(serviceAddr, &id),
				resource.TestCheckResourceAttr(serviceAddr, "env.%", "2"),
				resource.TestCheckResourceAttr(serviceAddr, "env.TZ", "UTC"),
				resource.TestCheckNoResourceAttr(serviceAddr, "env.APP_TOKEN"),
			),
		},
		{
			// Removing the argument removes every override.
			Config:           serviceEnvConfig(h, name, ""),
			ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(serviceAddr, &id),
				resource.TestCheckNoResourceAttr(serviceAddr, "env.%"),
				func(s *terraform.State) error {
					d, err := h.client.GetService(context.Background(), mustID(s.RootModule().Resources[serviceAddr].Primary.ID))
					if err != nil {
						return err
					}
					if env, ok := serverEnv(d); ok && len(env) > 0 {
						return fmt.Errorf("the service still has overrides %v", env)
					}
					return nil
				},
			),
		},
		{
			Config:      serviceEnvConfig(h, name, `env = { POSTGRES_USER = "root" }`),
			ExpectError: regexp.MustCompile(`POSTGRES_USER`),
		},
		{Config: serviceEnvConfig(h, name, ""), PlanOnly: true},
	}
}

func TestUnitServiceEnv(t *testing.T) {
	h := unitHarness(t)
	h.run(serviceEnvSteps(h), h.serviceDestroyed())
}

func TestAccServiceEnv(t *testing.T) {
	h := accHarness(t)
	h.run(serviceEnvSteps(h), h.serviceDestroyed())
}

// An override changed outside Terraform shows as drift and is set back; a
// masked secret is taken as unchanged.
func TestUnitServiceEnvDrift(t *testing.T) {
	h := unitHarness(t)
	cfg := serviceEnvConfig(h, "db", `env = { TZ = "UTC", APP_TOKEN = "s-1" }`)
	h.run([]resource.TestStep{
		{Config: cfg, ConfigPlanChecks: emptyPlanAfterApply()},
		{
			PreConfig: func() {
				h.fake.with(func() {
					for _, s := range h.fake.services {
						s.params["env"] = map[string]string{"TZ": "Asia/Tokyo", "APP_TOKEN": "changed", "ADDED": "x"}
					}
				})
			},
			Config:           cfg,
			ConfigPlanChecks: expectAction(serviceAddr, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				var env map[string]string
				h.fake.with(func() {
					for _, s := range h.fake.services {
						env, _ = s.params["env"].(map[string]string)
					}
				})
				// APP_TOKEN reads back masked: Terraform cannot see it changed.
				if fmt.Sprint(env) != fmt.Sprint(map[string]string{"TZ": "UTC", "APP_TOKEN": "changed"}) {
					return fmt.Errorf("overrides are %v after the apply", env)
				}
				return nil
			},
		},
	}, h.serviceDestroyed())
}

// Temps before 2026-11-30 has no overrides: the apply fails instead of
// leaving a diff that never converges.
func TestUnitServiceEnvOldServer(t *testing.T) {
	h := unitHarness(t)
	h.fake.noEnvOverrides = true
	h.run([]resource.TestStep{
		{Config: serviceEnvConfig(h, "db", ""), ConfigPlanChecks: emptyPlanAfterApply()},
		{Config: serviceEnvConfig(h, "db", `env = { TZ = "UTC" }`), ExpectError: regexp.MustCompile(`Environment overrides not applied`)},
		{Config: serviceEnvConfig(h, "db", ""), PlanOnly: true},
	}, h.serviceDestroyed())
}

func TestUnitServiceEnvNotInParameters(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{{
		Config: h.config(`
resource "temps_service" "db" {
  name                = "db"
  service_type        = "postgres"
  parameters          = { database = "app", env = "{}" }
  deletion_protection = false
}`),
		ExpectError: regexp.MustCompile(`env argument`),
	}}, nil)
}

func serviceLinkAliasConfig(h *harness, aliases string) string {
	return serviceLinkAliasBase(h, fmt.Sprintf(`
resource "temps_service_link" "web_db" {
  service_id  = temps_service.db.id
  project_id  = temps_project.parent.id
  %s
}`, aliases))
}

// serviceLinkAliasBase is a project and a PostgreSQL service, then extra.
func serviceLinkAliasBase(h *harness, extra string) string {
	return h.config(h.projectConfig("alias")+`
resource "temps_service" "db" {
  name                = %q
  service_type        = "postgres"
  parameters          = { database = "app", username = "app" }
  deletion_protection = false
}
%s`, h.name("aliasdb"), extra)
}

// env_aliases are sent when the link is created; Temps does not return
// them, so state keeps the configured ones and a change replaces the link.
func TestUnitServiceLinkEnvAliases(t *testing.T) {
	h := unitHarness(t)
	aliases := func(want map[string]string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			id := mustID(s.RootModule().Resources[linkAddr].Primary.ID)
			var got map[string]string
			h.fake.with(func() { got = h.fake.linkAliases[id] })
			if fmt.Sprint(got) != fmt.Sprint(want) {
				return fmt.Errorf("link %d was created with aliases %v, want %v", id, got, want)
			}
			return nil
		}
	}
	h.run([]resource.TestStep{
		{
			Config:           serviceLinkAliasConfig(h, `env_aliases = { DATABASE_URL = "POSTGRES_URL" }`),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(linkAddr, "env_aliases.DATABASE_URL", "POSTGRES_URL"),
				aliases(map[string]string{"DATABASE_URL": "POSTGRES_URL"}),
			),
		},
		{
			ResourceName: linkAddr, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: stateID(linkAddr, "service_id", "project_id"), ImportStateVerifyIgnore: []string{"env_aliases"},
		},
		{
			Config:           serviceLinkAliasConfig(h, `env_aliases = { DB_URL = "POSTGRES_URL" }`),
			ConfigPlanChecks: expectAction(linkAddr, plancheck.ResourceActionReplace),
			Check:            aliases(map[string]string{"DB_URL": "POSTGRES_URL"}),
		},
		{
			Config:           serviceLinkAliasConfig(h, ""),
			ConfigPlanChecks: expectAction(linkAddr, plancheck.ResourceActionReplace),
			Check:            aliases(nil),
		},
	}, h.serviceLinkDestroyed())
}

// Importing a link whose configuration has env_aliases takes the configured
// aliases as they are instead of unlinking and relinking (Temps never
// returns them, so the imported state has none).
func TestUnitServiceLinkEnvAliasesImport(t *testing.T) {
	h := unitHarness(t)
	const cfg = `env_aliases = { DATABASE_URL = "POSTGRES_URL" }`
	var id string
	created := map[string]string{"DATABASE_URL": "POSTGRES_URL"}
	unchanged := func(*terraform.State) error {
		lid := mustID(id)
		var got map[string]string
		var n int
		h.fake.with(func() { got, n = h.fake.linkAliases[lid], len(h.fake.links) })
		if fmt.Sprint(got) != fmt.Sprint(created) || n != 1 {
			return fmt.Errorf("link %d has aliases %v (%d links), want the original link with %v", lid, got, n, created)
		}
		return nil
	}
	forget := serviceLinkAliasBase(h, `
removed {
  from = temps_service_link.web_db
  lifecycle {
    destroy = false
  }
}`)
	imported := serviceLinkAliasBase(h, `
import {
  to = temps_service_link.web_db
  id = "${temps_service.db.id}/${temps_project.parent.id}"
}

resource "temps_service_link" "web_db" {
  service_id  = temps_service.db.id
  project_id  = temps_project.parent.id
  `+cfg+`
}`)
	h.run([]resource.TestStep{
		{Config: serviceLinkAliasConfig(h, cfg), Check: sameID(linkAddr, &id)},
		{Config: forget, Check: func(s *terraform.State) error {
			if _, ok := s.RootModule().Resources[linkAddr]; ok {
				return fmt.Errorf("%s is still in state", linkAddr)
			}
			return unchanged(s)
		}},
		{
			Config:           imported,
			ConfigPlanChecks: expectAction(linkAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(linkAddr, &id),
				resource.TestCheckResourceAttr(linkAddr, "env_aliases.DATABASE_URL", "POSTGRES_URL"),
				unchanged,
			),
		},
		{Config: imported, PlanOnly: true},
		{
			// Once state holds aliases, changing them relinks.
			Config:           serviceLinkAliasConfig(h, `env_aliases = { DB_URL = "POSTGRES_URL" }`),
			ConfigPlanChecks: expectAction(linkAddr, plancheck.ResourceActionReplace),
		},
	}, h.serviceLinkDestroyed())
}
