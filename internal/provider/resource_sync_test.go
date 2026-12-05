// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// emptyCheck fails when the fake still holds objects after destroy.
func emptyCheck(what string, n func() int) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if left := n(); left != 0 {
			return fmt.Errorf("%d %s left after destroy", left, what)
		}
		return nil
	}
}

// ------------------------------------------------------------ target monitors

const targetAddr = "temps_target_monitor.api"

func targetConfig(f *moreFake, name, target, check, extra string) string {
	return f.config(`
resource "temps_target_monitor" "api" {
  project_id = 8
  name       = %q
  target     = %q
  check      = jsonencode(%s)
  %s
}`, name, target, check, extra)
}

// A target monitor keeps its ID through every change; settings Temps fills
// in are not compared, and request headers are write-only.
func TestUnitTargetMonitor(t *testing.T) {
	f := newMoreFake(t)
	var id string
	runEngine(t, []resource.TestStep{
		{
			Config: targetConfig(f, "API", "https://api.example.com/health", `{ kind = "http", expected_status = ["2xx"] }`,
				`request = jsonencode({ headers = [{ name = "Authorization", value = "Bearer t-1" }] })`),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(targetAddr, &id),
				resource.TestCheckResourceAttr(targetAddr, "check_kind", "http"),
				resource.TestCheckResourceAttr(targetAddr, "check_interval_seconds", "60"),
				resource.TestCheckResourceAttr(targetAddr, "probe_from_nodes", "false"),
				resource.TestCheckResourceAttr(targetAddr, "header_names.0", "Authorization"),
				resource.TestCheckResourceAttr(targetAddr, "monitor_url", "https://api.example.com/health"),
				func(*terraform.State) error {
					b := f.body("POST /api/projects/8/monitors/targets")
					req, _ := b["request"].(map[string]any)
					if fmt.Sprint(req["headers"]) != "[map[name:Authorization value:Bearer t-1]]" {
						return fmt.Errorf("create sent request %v", b["request"])
					}
					return nil
				},
			),
		},
		{
			ResourceName: targetAddr, ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"request", "check"},
		},
		{
			// Changing the kind, target, interval and locations is one PATCH.
			Config: targetConfig(f, "API TLS", "api.example.com:443", `{ kind = "tls", warn_days = 21 }`,
				"check_interval_seconds = 120\n  probe_from_nodes = true"),
			ConfigPlanChecks: expectAction(targetAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(targetAddr, &id),
				resource.TestCheckResourceAttr(targetAddr, "check_kind", "tls"),
				resource.TestCheckResourceAttr(targetAddr, "target", "api.example.com:443"),
				resource.TestCheckResourceAttr(targetAddr, "check_interval_seconds", "120"),
				resource.TestCheckResourceAttr(targetAddr, "probe_from_nodes", "true"),
				func(*terraform.State) error {
					// Removing the request removes the stored headers.
					b := f.body("PATCH /api/projects/8/monitors/" + strings.TrimPrefix(id, "8/") + "/target") // id is <project_id>/<monitor_id>
					if fmt.Sprint(b["request"]) != "map[headers:[]]" {
						return fmt.Errorf("update sent request %v, want the headers cleared", b["request"])
					}
					return nil
				},
			),
		},
		// Temps answers the settings left out as null; an imported
		// monitor reads the same as the configured one.
		{
			ResourceName: targetAddr, ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"request"},
		},
		{
			Config:      targetConfig(f, "API TLS", "api.example.com:443", `{ kind = "tls" }`, "check_interval_seconds = 10"),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`at most every 30 seconds`),
		},
		{Config: targetConfig(f, "API TLS", "api.example.com:443", `{ kind = "tls" }`, ""), PlanOnly: true, ExpectNonEmptyPlan: true},
	}, emptyCheck("target monitors", func() (n int) { f.with(func() { n = len(f.sync.targets) }); return }))
}

// A check changed outside Terraform shows as a change; settings Temps fills
// in on its own do not.
func TestUnitTargetMonitorDrift(t *testing.T) {
	f := newMoreFake(t)
	cfg := targetConfig(f, "DNS", "example.com", `{ kind = "dns", record_type = "A" }`, "")
	runEngine(t, []resource.TestStep{
		{Config: cfg, ConfigPlanChecks: emptyPlanAfterApply()},
		{
			PreConfig: func() {
				f.with(func() {
					for _, m := range f.sync.targets {
						m["check"].(map[string]any)["check"].(map[string]any)["record_type"] = "AAAA"
					}
				})
			},
			Config:           cfg,
			ConfigPlanChecks: expectAction(targetAddr, plancheck.ResourceActionUpdate),
		},
	}, nil)
}

// The keyword assertion of the documented example: Temps needs `text`.
func TestUnitTargetMonitorKeyword(t *testing.T) {
	f := newMoreFake(t)
	runEngine(t, []resource.TestStep{
		{
			Config:      targetConfig(f, "API", "https://api.example.com/health", `{ kind = "http", keyword = { contains = "ok" } }`, ""),
			ExpectError: regexp.MustCompile(`missing\s+field\s+.text.`),
		},
		{
			Config:           targetConfig(f, "API", "https://api.example.com/health", `{ kind = "http", expected_status = ["2xx"], keyword = { text = "ok" } }`, ""),
			ConfigPlanChecks: emptyPlanAfterApply(),
		},
	}, nil)
}

// An imported monitor reads every setting Temps stored, defaults included;
// a configuration that leaves the defaults out imports without a change.
func TestUnitTargetMonitorImportKeepsDefaults(t *testing.T) {
	for name, check := range map[string]string{
		"http": `{ kind = "http", expected_status = ["2xx"] }`,
		"bare": `{ kind = "http" }`,
		"dns":  `{ kind = "dns", record_type = "A" }`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newMoreFake(t)
			cfg := targetConfig(f, "API", "https://api.example.com/health", check, "")
			runEngine(t, []resource.TestStep{
				{Config: cfg},
				{
					Config: cfg, ResourceName: targetAddr, ImportState: true, ImportStateKind: resource.ImportBlockWithID,
					ImportPlanChecks: resource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(targetAddr, plancheck.ResourceActionNoop),
					}},
				},
			}, nil)
		})
	}
}

// Leaving out a setting stored at a value other than its default still
// changes it, after an import too.
func TestUnitTargetMonitorImportedSettingRemoved(t *testing.T) {
	f := newMoreFake(t)
	full := targetConfig(f, "API", "https://api.example.com/health", `{ kind = "http", method = "HEAD", expected_status = ["2xx"] }`, "")
	runEngine(t, []resource.TestStep{
		{Config: full},
		{
			Config:       targetConfig(f, "API", "https://api.example.com/health", `{ kind = "http", expected_status = ["2xx"] }`, ""),
			ResourceName: targetAddr, ImportState: true, ImportStateKind: resource.ImportBlockWithID,
			ExpectError: regexp.MustCompile(`expected a no-op import operation, got "\[update\]"|expected a no-op import operation`),
		},
	}, nil)
}

// A target monitor can be created paused, resumed and paused again in place;
// pausing it outside Terraform shows as a change.
func TestUnitTargetMonitorPause(t *testing.T) {
	f := newMoreFake(t)
	var id string
	active := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var got any
			f.with(func() {
				for _, m := range f.sync.targets {
					got = m["is_active"]
				}
			})
			if got != want {
				return fmt.Errorf("monitor is_active = %v, want %t", got, want)
			}
			return nil
		}
	}
	check := `{ kind = "tcp" }`
	runEngine(t, []resource.TestStep{
		{
			Config:           targetConfig(f, "DB", "db.example.com:5432", check, "is_active = false"),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(sameID(targetAddr, &id), active(false),
				resource.TestCheckResourceAttr(targetAddr, "is_active", "false")),
		},
		{ResourceName: targetAddr, ImportState: true, ImportStateVerify: true},
		{
			Config:           targetConfig(f, "DB", "db.example.com:5432", check, ""),
			ConfigPlanChecks: expectAction(targetAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(sameID(targetAddr, &id), active(true)),
		},
		{
			PreConfig: func() {
				f.with(func() {
					for _, m := range f.sync.targets {
						m["is_active"] = false
					}
				})
			},
			Config:           targetConfig(f, "DB", "db.example.com:5432", check, ""),
			ConfigPlanChecks: expectAction(targetAddr, plancheck.ResourceActionUpdate),
			Check:            active(true),
		},
	}, nil)
	if b := f.body("POST /api/projects/8/monitors/targets"); b["is_active"] != nil {
		t.Fatalf("create sent is_active %v", b["is_active"])
	}
}

// --------------------------------------------------------- log saved search

const searchAddr = "temps_log_saved_search.errors"

func searchConfig(f *moreFake, extra string) string {
	return f.config(`
resource "temps_log_saved_search" "errors" {
  project_id = 8
  name       = "Errors"
  %s
}`, extra)
}

func TestUnitLogSavedSearch(t *testing.T) {
	f := newMoreFake(t)
	var id string
	runEngine(t, []resource.TestStep{
		{
			// Every log line of the project, with Temps' defaults.
			Config:           searchConfig(f, ""),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(searchAddr, &id),
				resource.TestCheckResourceAttr(searchAddr, "query", "{}"),
				resource.TestCheckResourceAttr(searchAddr, "time_range", "1h"),
				resource.TestCheckResourceAttr(searchAddr, "pinned", "false"),
				resource.TestCheckResourceAttr(searchAddr, "alert_count", "0"),
			),
		},
		{
			Config: searchConfig(f, `description = "5xx and errors"
  query       = jsonencode({ levels = ["ERROR"], text = "timeout", attrs = ["http.status_code>499"] })
  time_range  = "24h"
  pinned      = true`),
			ConfigPlanChecks: expectAction(searchAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(searchAddr, &id),
				resource.TestCheckResourceAttr(searchAddr, "time_range", "24h"),
				resource.TestCheckResourceAttr(searchAddr, "description", "5xx and errors"),
			),
		},
		{ResourceName: searchAddr, ImportState: true, ImportStateVerify: true},
		{
			// Dropping a filter and the description clears them.
			Config:           searchConfig(f, `query = jsonencode({ levels = ["ERROR"] })`),
			ConfigPlanChecks: expectAction(searchAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckNoResourceAttr(searchAddr, "description"),
				func(*terraform.State) error {
					var q map[string]any
					f.with(func() {
						for _, s := range f.sync.searches {
							q = s["query"].(map[string]any)
						}
					})
					if q["text"] != nil || len(q["attrs"].([]any)) != 0 || fmt.Sprint(q["levels"]) != "[ERROR]" {
						return fmt.Errorf("stored query is %v", q)
					}
					return nil
				},
			),
		},
		{
			Config:      searchConfig(f, `time_range = "90s"`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`value must be one of`),
		},
		{Config: searchConfig(f, `query = jsonencode({ levels = ["ERROR"] })`), PlanOnly: true},
		{
			// Temps leaves out a filter set to its default (source
			// "collected") or to an empty list; writing one explicitly
			// still applies cleanly and plans nothing afterwards.
			Config:           searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check:            sameID(searchAddr, &id),
		},
		{
			// Those explicit defaults are still compared: changing them
			// outside Terraform shows up as drift and is put back.
			PreConfig: func() {
				f.with(func() {
					for _, s := range f.sync.searches {
						s["query"].(map[string]any)["source"] = "application"
					}
				})
			},
			Config:             searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config:           searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`),
			ConfigPlanChecks: expectAction(searchAddr, plancheck.ResourceActionUpdate),
			Check:            searchSource(f, "collected"),
		},
		{
			PreConfig: func() {
				f.with(func() {
					for _, s := range f.sync.searches {
						s["query"].(map[string]any)["envs"] = []any{"production"}
					}
				})
			},
			Config:             searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config:           searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`),
			ConfigPlanChecks: expectAction(searchAddr, plancheck.ResourceActionUpdate),
		},
		{Config: searchConfig(f, `query = jsonencode({ source = "collected", levels = ["ERROR"], envs = [] })`), PlanOnly: true},
	}, emptyCheck("saved searches", func() (n int) { f.with(func() { n = len(f.sync.searches) }); return }))
}

// searchSource checks the source filter Temps stores for the only search.
func searchSource(f *moreFake, want string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		var got any
		f.with(func() {
			for _, s := range f.sync.searches {
				got = s["query"].(map[string]any)["source"]
			}
		})
		if got != want {
			return fmt.Errorf("stored source is %v, want %s", got, want)
		}
		return nil
	}
}

// --------------------------------------------------------- egress recording

const egressAddr = "temps_environment_egress_recording.prod"

func egressConfig(f *moreFake, env int, extra string) string {
	return f.config(`
resource "temps_environment_egress_recording" "prod" {
  project_id     = 8
  environment_id = %d
  %s
}`, env, extra)
}

// Recording is switched on, off and back on in place, and destroying the
// resource switches it off.
func TestUnitEnvironmentEgressRecording(t *testing.T) {
	f := newMoreFake(t)
	recording := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var on bool
			f.with(func() { on = f.sync.egress[30] })
			if on != want {
				return fmt.Errorf("environment 30 records: %t, want %t", on, want)
			}
			return nil
		}
	}
	runEngine(t, []resource.TestStep{
		{
			Config:           egressConfig(f, 30, ""),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				recording(true),
				resource.TestCheckResourceAttr(egressAddr, "id", "8/30"),
				resource.TestCheckResourceAttr(egressAddr, "configured", "true"),
			),
		},
		{ResourceName: egressAddr, ImportState: true, ImportStateVerify: true},
		{
			Config:           egressConfig(f, 30, "enabled = false"),
			ConfigPlanChecks: expectAction(egressAddr, plancheck.ResourceActionUpdate),
			Check:            recording(false),
		},
		{Config: egressConfig(f, 30, ""), ConfigPlanChecks: expectAction(egressAddr, plancheck.ResourceActionUpdate), Check: recording(true)},
	}, recording(false))
}

// A Docker Compose environment cannot record: the apply says why.
func TestUnitEnvironmentEgressRecordingRefused(t *testing.T) {
	f := newMoreFake(t)
	runEngine(t, []resource.TestStep{{
		Config:      egressConfig(f, 31, ""),
		ExpectError: regexp.MustCompile(`Docker\s+Compose`),
	}}, nil)
}

// ----------------------------------------------------------- private ingress

const privateAddr = "temps_private_ingress.this"

func privateConfig(f *moreFake, body string) string {
	return f.config(`
resource "temps_private_ingress" "this" {
  %s
}`, body)
}

func TestUnitPrivateIngress(t *testing.T) {
	f := newMoreFake(t)
	runEngine(t, []resource.TestStep{
		{
			// Left out, admit is the listen address's own network.
			Config:           privateConfig(f, `listen = "tailscale"`),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(privateAddr, "admit.0", "100.64.0.0/10"),
				resource.TestCheckResourceAttr(privateAddr, "serving", "tailscale"),
				func(*terraform.State) error {
					b := f.body("PUT /api/settings/private-ingress")
					if b["create_only"] != true || b["tailscale_serve"] != false {
						return fmt.Errorf("create sent %v", b)
					}
					return nil
				},
			),
		},
		{ResourceName: privateAddr, ImportState: true, ImportStateId: "private_ingress", ImportStateVerify: true},
		{
			Config:           privateConfig(f, "listen = \"10.8.0.1\"\n  admit = [\"10.8.0.0/24\", \"10.9.0.0/24\"]"),
			ConfigPlanChecks: expectAction(privateAddr, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(privateAddr, "admit.#", "2"),
				func(*terraform.State) error {
					if b := f.body("PUT /api/settings/private-ingress"); b["create_only"] != nil {
						return fmt.Errorf("an update must not be create-only: sent %v", b)
					}
					return nil
				},
			),
		},
		{
			// A consent withdrawn elsewhere is given again.
			PreConfig:        func() { f.with(func() { f.sync.consent = nil }) },
			Config:           privateConfig(f, "listen = \"10.8.0.1\"\n  admit = [\"10.8.0.0/24\", \"10.9.0.0/24\"]"),
			ConfigPlanChecks: expectAction(privateAddr, plancheck.ResourceActionCreate),
		},
	}, func(*terraform.State) error {
		var c map[string]any
		f.with(func() { c = f.sync.consent })
		if c != nil {
			return fmt.Errorf("consent %v left after destroy", c)
		}
		return nil
	})
}

// A consent given elsewhere is not replaced by a create: import it.
func TestUnitPrivateIngressRefusesExistingConsent(t *testing.T) {
	f := newMoreFake(t)
	f.with(func() { f.sync.consent = map[string]any{"listen": "10.0.0.2", "admit": []any{"10.0.0.0/24"}} })
	runEngine(t, []resource.TestStep{{
		Config:      privateConfig(f, `listen = "tailscale"`),
		ExpectError: regexp.MustCompile(`already given`),
	}}, nil)
}

// --------------------------------------------------- node public ingress lease

const nodeIngressAddr = "temps_node_public_ingress.edge"

func nodeIngressConfig(f *moreFake, extra string) string {
	return f.config(`
resource "temps_node_public_ingress" "edge" {
  node_id = 7
  enabled = true
  %s
}`, extra)
}

func TestUnitNodePublicIngressLease(t *testing.T) {
	f := newMoreFake(t)
	lease := func(want any) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var got any
			f.with(func() { got = f.sync.ingress[7]["lease_secs"] })
			if fmt.Sprint(got) != fmt.Sprint(want) {
				return fmt.Errorf("lease is %v, want %v", got, want)
			}
			return nil
		}
	}
	runEngine(t, []resource.TestStep{
		{
			// Left out, the lease is Temps' and no lease call is made.
			Config:           nodeIngressConfig(f, ""),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				lease(nil), resource.TestCheckNoResourceAttr(nodeIngressAddr, "lease_secs"),
				func(*terraform.State) error {
					if n := f.count("PUT /api/internal/nodes/7/public-ingress/lease"); n != 0 {
						return fmt.Errorf("%d lease calls without a configured lease", n)
					}
					return nil
				},
			),
		},
		{
			Config:           nodeIngressConfig(f, "lease_secs = 86400"),
			ConfigPlanChecks: expectAction(nodeIngressAddr, plancheck.ResourceActionUpdate),
			Check:            resource.ComposeAggregateTestCheckFunc(lease(86400), resource.TestCheckResourceAttr(nodeIngressAddr, "lease_secs", "86400")),
		},
		{ResourceName: nodeIngressAddr, ImportState: true, ImportStateVerify: true},
		{
			// Changing only the ports leaves the lease alone.
			Config:           nodeIngressConfig(f, "lease_secs = 86400\n  http_port = 8080"),
			ConfigPlanChecks: expectAction(nodeIngressAddr, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				if n := f.count("PUT /api/internal/nodes/7/public-ingress/lease"); n != 1 {
					return fmt.Errorf("%d lease calls, want 1", n)
				}
				return nil
			},
		},
		{
			// Removing it goes back to the default.
			Config:           nodeIngressConfig(f, "http_port = 8080"),
			ConfigPlanChecks: expectAction(nodeIngressAddr, plancheck.ResourceActionUpdate),
			Check:            lease(nil),
		},
	}, nil)
}

// Temps before 2026-12-03 has no lease: leaving it out works, setting it
// fails the apply.
func TestUnitNodePublicIngressLeaseOldServer(t *testing.T) {
	f := newMoreFake(t)
	f.with(func() { f.sync.noLease = true })
	runEngine(t, []resource.TestStep{
		{Config: nodeIngressConfig(f, ""), ConfigPlanChecks: emptyPlanAfterApply()},
		{Config: nodeIngressConfig(f, "lease_secs = 3600"), ExpectError: regexp.MustCompile(`(?s)no public ingress lease.*2026-12-03`)},
		// Removing it again converges without the lease endpoint.
		{Config: nodeIngressConfig(f, ""), ConfigPlanChecks: emptyPlanAfterApply()},
	}, nil)
}

func TestUnitNumericIDOutputs(t *testing.T) {
	f := newMoreFake(t)
	runEngine(t, []resource.TestStep{{
		Config: f.config(`
resource "temps_target_monitor" "api" {
  project_id = 8
  name       = "API"
  target     = "api.example.com:443"
  check      = jsonencode({ kind = "tcp" })
}

resource "temps_log_saved_search" "errors" {
  project_id = 8
  name       = "Errors"
}`),
		ConfigPlanChecks: emptyPlanAfterApply(),
		Check: resource.ComposeAggregateTestCheckFunc(
			func(s *terraform.State) error {
				for addr, attr := range map[string]string{targetAddr: "monitor_id", searchAddr: "saved_search_id"} {
					rs := s.RootModule().Resources[addr].Primary
					if "8/"+rs.Attributes[attr] != rs.ID {
						return fmt.Errorf("%s.%s = %q, ID %q", addr, attr, rs.Attributes[attr], rs.ID)
					}
				}
				return nil
			},
		),
	}}, nil)
}
