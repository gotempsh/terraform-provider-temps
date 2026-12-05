// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/gotempsh/terraform-provider-temps/internal/client"
)

const (
	monitorAddr = "temps_monitor.web"
	pageAddr    = "temps_status_page.public"
	domainAddr  = "temps_status_page_domain.custom"
)

func monitorConfig(h *harness, name, checkPath string, extra ...string) string {
	return h.config(h.projectConfig("mon")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = %q
  monitor_type   = "health"
  check_path     = %q
  %s
}`, name, checkPath, strings.Join(extra, "\n  "))
}

// sameID checks that addr keeps the ID recorded in *id, recording it first.
func sameID(addr string, id *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s not in state", addr)
		}
		if *id == "" {
			*id = rs.Primary.ID
		} else if rs.Primary.ID != *id {
			return fmt.Errorf("%s was replaced: ID %s, was %s", addr, rs.Primary.ID, *id)
		}
		return nil
	}
}

func monitorSteps(h *harness) []resource.TestStep {
	var id string
	return []resource.TestStep{
		{
			Config:           monitorConfig(h, "web", "/healthz"),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(monitorAddr, &id),
				resource.TestCheckResourceAttr(monitorAddr, "check_path", "/healthz"),
				resource.TestCheckResourceAttr(monitorAddr, "check_interval_seconds", "60"),
				resource.TestCheckResourceAttr(monitorAddr, "accepted_statuses.#", "0"),
				resource.TestMatchResourceAttr(monitorAddr, "monitor_url", regexp.MustCompile(`/healthz$`)),
			),
		},
		{ResourceName: monitorAddr, ImportState: true, ImportStateVerify: true},
		{
			Config:           monitorConfig(h, "web", "/ready"),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check:            resource.TestCheckResourceAttr(monitorAddr, "check_path", "/ready"),
		},
		{
			// Renaming, rescheduling and accepting other statuses keep the
			// monitor and its history.
			Config: monitorConfig(h, "web-renamed", "/ready", "check_interval_seconds = 120",
				`accepted_statuses = ["2xx", "401", "500-503"]`),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(monitorAddr, &id),
				resource.TestCheckResourceAttr(monitorAddr, "name", "web-renamed"),
				resource.TestCheckResourceAttr(monitorAddr, "check_interval_seconds", "120"),
				resource.TestCheckResourceAttr(monitorAddr, "accepted_statuses.#", "3"),
				resource.TestCheckResourceAttr(monitorAddr, "accepted_statuses.2", "500-503"),
			),
		},
		{
			// Removing the argument restores the default.
			Config:           monitorConfig(h, "web-renamed", "/ready", "check_interval_seconds = 120"),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(monitorAddr, &id),
				resource.TestCheckResourceAttr(monitorAddr, "accepted_statuses.#", "0"),
			),
		},
		{
			Config:           webMonitorConfig(h),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionReplace),
			Check:            resource.TestCheckResourceAttr(monitorAddr, "monitor_type", "web"),
		},
	}
}

func webMonitorConfig(h *harness) string {
	return h.config(h.projectConfig("mon") + `
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web-renamed"
  monitor_type   = "web"
  check_path     = "/ready"
}`)
}

// A server from v0.1.0-beta.63 to beta.65 renames in place but has no
// accepted statuses: leaving them out works, setting them is refused.
func TestUnitMonitorBeforeAcceptedStatuses(t *testing.T) {
	h := unitHarness(t)
	h.fake.monitorRelease = "beta.65"
	var id string
	h.run([]resource.TestStep{
		{Config: monitorConfig(h, "web", "/healthz"), ConfigPlanChecks: emptyPlanAfterApply(), Check: sameID(monitorAddr, &id)},
		{
			Config:           monitorConfig(h, "web-renamed", "/healthz", "check_interval_seconds = 90"),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(sameID(monitorAddr, &id), resource.TestCheckResourceAttr(monitorAddr, "name", "web-renamed")),
		},
		{
			Config:      monitorConfig(h, "web-renamed", "/healthz", "check_interval_seconds = 90", `accepted_statuses = ["2xx"]`),
			ExpectError: regexp.MustCompile(`(?s)kept its accepted_statuses.*2026-12-03`),
		},
	}, h.monitorDestroyed())
}

func TestUnitMonitorAcceptedStatusesOnCreateOldServer(t *testing.T) {
	h := unitHarness(t)
	h.fake.monitorRelease = "beta.65"
	h.run([]resource.TestStep{{
		Config:      monitorConfig(h, "web", "/healthz", `accepted_statuses = ["2xx"]`),
		ExpectError: regexp.MustCompile(`does not support accepted_statuses`),
	}}, h.monitorDestroyed())
}

// v0.1.0-beta.62 changes only check_path, which every PATCH must carry: a
// rename or a new interval with the path unchanged resends the current path
// and fails with what to do, not with the server's 422.
func TestUnitMonitorRenameOnBeta62(t *testing.T) {
	h := unitHarness(t)
	h.fake.monitorRelease = "beta.62"
	var id string
	stored := func(name, path string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var m client.Monitor
			h.fake.with(func() { m = *h.fake.monitors[mustID(id)] })
			if m.Name != name || m.CheckPath == nil || *m.CheckPath != path {
				return fmt.Errorf("monitor is %q on %v, want %q on %s", m.Name, m.CheckPath, name, path)
			}
			return nil
		}
	}
	h.run([]resource.TestStep{
		{Config: monitorConfig(h, "web", "/healthz"), ConfigPlanChecks: emptyPlanAfterApply(), Check: sameID(monitorAddr, &id)},
		{
			Config:           monitorConfig(h, "web", "/ready"),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(sameID(monitorAddr, &id), stored("web", "/ready")),
		},
		{
			Config:      monitorConfig(h, "web-renamed", "/ready"),
			ExpectError: regexp.MustCompile(`(?s)kept its name.*beta\.63`),
		},
		{
			Config:      monitorConfig(h, "web", "/ready", "check_interval_seconds = 90"),
			ExpectError: regexp.MustCompile(`(?s)kept its check_interval_seconds.*beta\.63`),
		},
		{Config: monitorConfig(h, "web", "/ready"), PlanOnly: true, Check: stored("web", "/ready")},
	}, h.monitorDestroyed())
}

// On beta.62 a monitor without a path cannot be renamed, and the provider
// does not invent a path to get the PATCH accepted.
func TestUnitMonitorRenameWithoutPathOnBeta62(t *testing.T) {
	h := unitHarness(t)
	h.fake.monitorRelease = "beta.62"
	cfg := func(name string) string {
		return h.config(h.projectConfig("mon")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = %q
  monitor_type   = "health"
}`, name)
	}
	h.run([]resource.TestStep{
		{Config: cfg("web"), ConfigPlanChecks: emptyPlanAfterApply()},
		{Config: cfg("web-renamed"), ExpectError: regexp.MustCompile(`(?s)has no check_path.*beta\.63`)},
		{Config: cfg("web"), PlanOnly: true, Check: func(*terraform.State) error {
			var n int
			h.fake.with(func() { n = h.fake.monitorPathWrites })
			if n != 0 {
				return fmt.Errorf("%d PATCHes sent a check_path", n)
			}
			return nil
		}},
	}, h.monitorDestroyed())
}

// Newer servers only get check_path when it changes: resending it would
// discard probe results in flight.
func TestUnitMonitorRenameKeepsPath(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{
		{Config: monitorConfig(h, "web", "/healthz"), ConfigPlanChecks: emptyPlanAfterApply()},
		{
			Config:           monitorConfig(h, "web-renamed", "/healthz", "check_interval_seconds = 90"),
			ConfigPlanChecks: expectAction(monitorAddr, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				var n int
				h.fake.with(func() { n = h.fake.monitorPathWrites })
				if n != 0 {
					return fmt.Errorf("%d PATCHes sent an unchanged check_path", n)
				}
				return nil
			},
		},
	}, h.monitorDestroyed())
}

func TestUnitMonitorAcceptedStatusesValidation(t *testing.T) {
	h := unitHarness(t)
	for _, bad := range []string{`["2XX"]`, `["600"]`, `["2xx", "2xx"]`, `[" 200"]`, `["299-200x"]`} {
		h.run([]resource.TestStep{{
			Config:      monitorConfig(h, "web", "/healthz", "accepted_statuses = "+bad),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`accepted_statuses`),
		}}, nil)
	}
	h.run([]resource.TestStep{{
		Config: monitorConfig(h, " web", "/healthz"), PlanOnly: true, ExpectError: regexp.MustCompile(`trims`),
	}}, nil)
}

func (h *harness) monitorDestroyed() resource.TestCheckFunc {
	return h.destroyed("temps_monitor", func(rs *terraform.ResourceState) error {
		_, err := h.client.GetMonitor(context.Background(), mustID(rs.Primary.ID))
		return err
	})
}

func TestUnitMonitor(t *testing.T) {
	h := unitHarness(t)
	h.run(monitorSteps(h), h.monitorDestroyed())
}

func TestAccMonitor(t *testing.T) {
	h := accHarness(t)
	h.run(monitorSteps(h), h.monitorDestroyed())
}

func TestUnitMonitorValidation(t *testing.T) {
	h := unitHarness(t)
	for _, tc := range []struct{ body, want string }{
		{`check_path = "healthz"`, `must start with '/'`},
		{`check_path = "/health?x=1"`, `must not contain a query string`},
		{`check_interval_seconds = 10`, `value must be between 30 and 86400`},
		{`monitor_type = "tcp"`, `value must be one of`},
	} {
		h.run([]resource.TestStep{{
			Config: h.config(`
resource "temps_monitor" "web" {
  project_id     = 1
  environment_id = 1
  name           = "web"
  ` + tc.body + `
}`),
			ExpectError: regexp.MustCompile(tc.want),
		}}, nil)
	}
}

func statusPageConfig(h *harness, title string, published bool, displayName, theme string) string {
	return h.config(h.projectConfig("page")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web"
}

resource "temps_monitor" "api" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "api"
  check_path     = "/api/health"
}

resource "temps_status_page" "public" {
  title       = %q
  description = "Status of the example services."
  published   = %t

  monitors = [
    { monitor_id = temps_monitor.web.id, display_name = %q, group_name = "Core" },
    { monitor_id = temps_monitor.api.id, display_name = "API" },
  ]

  appearance = {
    theme                  = %q
    show_uptime_percentage = true
  }
}`, title, published, displayName, theme)
}

func statusPageSteps(h *harness) []resource.TestStep {
	return []resource.TestStep{
		{
			Config:           statusPageConfig(h, "Example status", true, "Web", "auto"),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(pageAddr, "published", "true"),
				resource.TestCheckResourceAttrSet(pageAddr, "slug"),
				resource.TestCheckResourceAttr(pageAddr, "monitors.#", "2"),
				resource.TestCheckResourceAttr(pageAddr, "monitors.0.display_name", "Web"),
				resource.TestCheckResourceAttr(pageAddr, "monitors.0.group_name", "Core"),
				resource.TestCheckResourceAttr(pageAddr, "monitors.1.display_name", "API"),
				resource.TestCheckResourceAttr(pageAddr, "appearance.theme", "auto"),
			),
		},
		{ResourceName: pageAddr, ImportState: true, ImportStateVerify: true},
		{
			Config:           statusPageConfig(h, "Example status page", false, "Website", "dark"),
			ConfigPlanChecks: expectAction(pageAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(pageAddr, "title", "Example status page"),
				resource.TestCheckResourceAttr(pageAddr, "published", "false"),
				resource.TestCheckResourceAttr(pageAddr, "monitors.0.display_name", "Website"),
				resource.TestCheckResourceAttr(pageAddr, "appearance.theme", "dark"),
			),
		},
	}
}

func (h *harness) statusPageDestroyed() resource.TestCheckFunc {
	return h.destroyed("temps_status_page", func(rs *terraform.ResourceState) error {
		_, err := h.client.GetStatusPage(context.Background(), mustID(rs.Primary.ID))
		return err
	})
}

func TestUnitStatusPage(t *testing.T) {
	h := unitHarness(t)
	h.run(statusPageSteps(h), h.statusPageDestroyed())
}

func TestAccStatusPage(t *testing.T) {
	h := accHarness(t)
	h.run(statusPageSteps(h), h.statusPageDestroyed())
}

func pagePasswordConfig(h *harness, version int) string {
	return h.config(h.projectConfig("pw")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web"
}

resource "temps_status_page" "public" {
  title                 = "Private status"
  monitors              = [{ monitor_id = temps_monitor.web.id, display_name = "Web" }]
  password_wo           = "v%d-password"
  password_wo_version   = %d
  subscriptions_enabled = true
}`, version, version)
}

func TestUnitStatusPagePasswordAndSubscriptions(t *testing.T) {
	h := unitHarness(t)
	password := func(want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var got string
			h.fake.with(func() {
				for _, p := range h.fake.pages {
					got = p.password
				}
			})
			if got != want {
				return errorf("server password = %q, want %q", got, want)
			}
			return nil
		}
	}
	h.run([]resource.TestStep{
		{
			Config: pagePasswordConfig(h, 1), ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				password("v1-password"),
				resource.TestCheckNoResourceAttr(pageAddr, "password_wo"),
				resource.TestCheckResourceAttr(pageAddr, "subscriptions_enabled", "true"),
			),
		},
		{Config: pagePasswordConfig(h, 2), Check: password("v2-password")},
		{
			Config: h.config(h.projectConfig("pw") + `
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web"
}

resource "temps_status_page" "public" {
  title    = "Private status"
  monitors = [{ monitor_id = temps_monitor.web.id, display_name = "Web" }]
}`),
			Check: password(""),
		},
	}, h.statusPageDestroyed())
}

// Servers without the password endpoint answer 404 with no body: the
// diagnostic says the server is too old instead of "not found".
func TestUnitStatusPagePasswordUnsupported(t *testing.T) {
	h := unitHarness(t)
	h.fake.noPagePasswd = true
	h.run([]resource.TestStep{{
		Config:      pagePasswordConfig(h, 1),
		ExpectError: regexp.MustCompile(`(?s)does not provide this endpoint`),
	}}, nil)
}

func domainConfig(h *harness, hostname string) string {
	return h.config(h.projectConfig("dom")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web"
}

resource "temps_status_page" "public" {
  title    = "Example status"
  monitors = [{ monitor_id = temps_monitor.web.id, display_name = "Web" }]
}

resource "temps_status_page_domain" "custom" {
  status_page_id = temps_status_page.public.id
  hostname       = %q
}`, hostname)
}

func domainSteps(h *harness) []resource.TestStep {
	host := h.prefix + ".status.example.com"
	return []resource.TestStep{
		{
			Config:           domainConfig(h, host),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(domainAddr, "hostname", host),
				resource.TestCheckResourceAttr(domainAddr, "verification_method", "http-01"),
				resource.TestCheckResourceAttrSet(domainAddr, "status"),
			),
		},
		{
			ResourceName: domainAddr, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: stateID(domainAddr, "status_page_id", "id"),
		},
		{
			// Only verify_on_apply is updatable (it is provider-side).
			Config: h.config(h.projectConfig("dom")+`
resource "temps_monitor" "web" {
  project_id     = temps_project.parent.id
  environment_id = data.temps_environment.production.id
  name           = "web"
}

resource "temps_status_page" "public" {
  title    = "Example status"
  monitors = [{ monitor_id = temps_monitor.web.id, display_name = "Web" }]
}

resource "temps_status_page_domain" "custom" {
  status_page_id  = temps_status_page.public.id
  hostname        = %q
  verify_on_apply = true
}`, host),
			ConfigPlanChecks: expectAction(domainAddr, plancheck.ResourceActionUpdate),
		},
		{
			Config:           domainConfig(h, "www."+host),
			ConfigPlanChecks: expectAction(domainAddr, plancheck.ResourceActionReplace),
			Check:            resource.TestCheckResourceAttr(domainAddr, "hostname", "www."+host),
		},
	}
}

func (h *harness) domainDestroyed() resource.TestCheckFunc {
	return h.destroyed("temps_status_page_domain", func(rs *terraform.ResourceState) error {
		_, err := h.client.GetStatusPageDomain(context.Background(), mustID(rs.Primary.Attributes["status_page_id"]), mustID(rs.Primary.ID))
		return err
	})
}

func TestUnitStatusPageDomain(t *testing.T) {
	h := unitHarness(t)
	h.run(domainSteps(h), h.domainDestroyed())
}

func TestAccStatusPageDomain(t *testing.T) {
	h := accHarness(t)
	h.run(domainSteps(h), h.domainDestroyed())
}

// setPagePublished flips the fake page's published state, as the console
// would, and returns the page ID.
func (h *harness) setPagePublished(published bool) int64 {
	var id int64
	h.fake.with(func() {
		for _, p := range h.fake.pages {
			p.p.IsPublished = published
			id = p.p.ID
		}
	})
	return id
}

func (h *harness) pagePublished(want bool) resource.TestCheckFunc {
	return func(*terraform.State) error {
		var got bool
		h.fake.with(func() {
			for _, p := range h.fake.pages {
				got = p.p.IsPublished
			}
		})
		if got != want {
			return fmt.Errorf("page is_published = %t, want %t", got, want)
		}
		return nil
	}
}

// published is read back from the page: a change made in the console is
// planned and reverted, and a refused publish fails the apply.
func TestUnitStatusPagePublishedDrift(t *testing.T) {
	h := unitHarness(t)
	h.run([]resource.TestStep{
		{Config: statusPageConfig(h, "Example status", true, "Web", "auto"), Check: h.pagePublished(true)},
		{
			PreConfig:        func() { h.setPagePublished(false) },
			Config:           statusPageConfig(h, "Example status", true, "Web", "auto"),
			ConfigPlanChecks: expectAction(pageAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(resource.TestCheckResourceAttr(pageAddr, "published", "true"), h.pagePublished(true)),
		},
		{
			PreConfig:        func() { h.setPagePublished(true) },
			Config:           statusPageConfig(h, "Example status", false, "Web", "auto"),
			ConfigPlanChecks: expectAction(pageAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(resource.TestCheckResourceAttr(pageAddr, "published", "false"), h.pagePublished(false)),
		},
		{
			PreConfig: func() {
				id := h.setPagePublished(false)
				h.fake.fail(fmt.Sprintf("POST /api/status-pages/%d/publish", id), 403, "Forbidden", "missing status_pages:write")
			},
			Config:      statusPageConfig(h, "Example status", true, "Web", "auto"),
			ExpectError: regexp.MustCompile(`(?s)Unable to change the published state of Temps status page.*403`),
		},
		{
			Config:           statusPageConfig(h, "Example status", true, "Web", "auto"),
			ConfigPlanChecks: expectAction(pageAddr, plancheck.ResourceActionUpdate),
			Check:            h.pagePublished(true),
		},
	}, h.statusPageDestroyed())
}
