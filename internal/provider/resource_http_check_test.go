// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const httpCheckAddr = "temps_http_check.api"

func httpCheckConfig(f *moreFake, spec string) string {
	return f.config(`
resource "temps_http_check" "api" {
  project_id = 8
  name       = "issuer"
  credential = "tok"
  spec       = jsonencode(%s)
}`, spec)
}

const httpCheckRecipe = `{
    url               = "https://Issuer.example.com?region=eu&api_key=s3cret"
    method            = "get"
    headers           = { "X-Api-Version" = "2", "X-Api-Secret" = "hidden" }
    credential_header = "Authorization"
    accepted_statuses = [200]
    expiration        = { field = { kind = "json_pointer", value = "/expires_at" }, warning_days = [14] }
  }`

// changeHTTPCheck edits the stored recipe of the only check, as a change
// made outside Terraform.
func changeHTTPCheck(f *moreFake, edit func(spec map[string]any)) func() {
	return func() {
		f.with(func() {
			for _, c := range f.httpChecks {
				edit(c["spec"].(map[string]any))
			}
		})
	}
}

func driftStep(f *moreFake, cfg string, edit func(map[string]any)) resource.TestStep {
	return resource.TestStep{
		PreConfig:        changeHTTPCheck(f, edit),
		Config:           cfg,
		ConfigPlanChecks: expectAction(httpCheckAddr, plancheck.ResourceActionUpdate),
	}
}

// Temps returns the recipe without header values and with credential query
// values masked: everything else changed outside Terraform shows in the plan.
func TestUnitHTTPCheckDrift(t *testing.T) {
	f := newMoreFake(t)
	cfg := httpCheckConfig(f, httpCheckRecipe)
	var id string
	runEngine(t, []resource.TestStep{
		{
			Config:           cfg,
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check:            sameID(httpCheckAddr, &id),
		},
		// Secrets Temps never returns cannot be compared.
		{
			PreConfig: changeHTTPCheck(f, func(s map[string]any) {
				s["url"] = "https://issuer.example.com/?region=eu&api_key=rotated"
				s["headers"] = map[string]any{"X-Api-Version": "2", "X-Api-Secret": "rotated"}
			}),
			Config: cfg, PlanOnly: true,
		},
		driftStep(f, cfg, func(s map[string]any) { s["accepted_statuses"] = []any{200, 204} }),
		driftStep(f, cfg, func(s map[string]any) { s["url"] = "https://issuer.example.com/?region=us&api_key=s3cret" }),
		driftStep(f, cfg, func(s map[string]any) { s["headers"].(map[string]any)["X-Extra"] = "1" }),
		driftStep(f, cfg, func(s map[string]any) { s["credential_prefix"] = "Token " }),
		driftStep(f, cfg, func(s map[string]any) {
			s["numeric_rules"] = []any{map[string]any{"name": "quota", "field": map[string]any{"kind": "header", "value": "X-Left"},
				"comparison": "below", "warning": 10, "critical": nil}}
		}),
		{
			Config: cfg, PlanOnly: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(httpCheckAddr, &id),
				func(*terraform.State) error {
					var spec map[string]any
					f.with(func() {
						for _, c := range f.httpChecks {
							spec = c["spec"].(map[string]any)
						}
					})
					if spec["url"] != "https://Issuer.example.com?region=eu&api_key=s3cret" || fmt.Sprint(spec["accepted_statuses"]) != "[200]" ||
						len(spec["headers"].(map[string]any)) != 2 || spec["numeric_rules"] != nil {
						return fmt.Errorf("recipe not restored: %v", spec)
					}
					return nil
				},
			),
		},
		{
			ResourceName: httpCheckAddr, ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"credential", "spec"},
		},
	}, httpChecksGone(f))
}

func httpChecksGone(f *moreFake) resource.TestCheckFunc {
	return func(*terraform.State) error {
		var n int
		f.with(func() { n = len(f.httpChecks) })
		if n != 0 {
			return fmt.Errorf("%d HTTP checks left", n)
		}
		return nil
	}
}

func localCheckConfig(f *moreFake, local string) string {
	return f.config(`
resource "temps_http_check" "api" {
  project_id = 8
  name       = "certs"
  kind       = "local"
  secret_id  = 5
  %s
}`, local)
}

func setLocalDays(f *moreFake, days ...any) func() {
	return func() {
		f.with(func() {
			for _, c := range f.httpChecks {
				c["local"] = map[string]any{"warning_days": days}
			}
		})
	}
}

// A local check reads back its warning days; left out, Temps uses the
// defaults, which match an unset `local`.
func TestUnitHTTPCheckLocalDrift(t *testing.T) {
	f := newMoreFake(t)
	unset := localCheckConfig(f, "")
	set := localCheckConfig(f, `local = jsonencode({ warning_days = [14] })`)
	runEngine(t, []resource.TestStep{
		{Config: unset, ConfigPlanChecks: emptyPlanAfterApply()},
		{PreConfig: setLocalDays(f, 3), Config: unset, ConfigPlanChecks: expectAction(httpCheckAddr, plancheck.ResourceActionUpdate)},
		{Config: set, ConfigPlanChecks: emptyPlanAfterApply()},
		{PreConfig: setLocalDays(f, 10), Config: set, ConfigPlanChecks: expectAction(httpCheckAddr, plancheck.ResourceActionUpdate)},
		{Config: localCheckConfig(f, `local = jsonencode({ warning_days = [30, 7, 1] })`), ConfigPlanChecks: emptyPlanAfterApply()},
		{Config: localCheckConfig(f, `local = jsonencode({})`), ConfigPlanChecks: emptyPlanAfterApply()},
		{Config: unset, ConfigPlanChecks: emptyPlanAfterApply()},
	}, httpChecksGone(f))
}

// Before 2026-11-28 Temps returned no recipe: the configured one is kept.
func TestUnitHTTPCheckWithoutRecipeView(t *testing.T) {
	f := newMoreFake(t)
	f.legacyHTTPCheckView = true
	cfg := httpCheckConfig(f, httpCheckRecipe)
	runEngine(t, []resource.TestStep{
		{Config: cfg, ConfigPlanChecks: emptyPlanAfterApply()},
		{PreConfig: changeHTTPCheck(f, func(s map[string]any) { s["accepted_statuses"] = []any{204} }), Config: cfg, PlanOnly: true},
	}, httpChecksGone(f))
}

// The configured URL and the one Temps returns (redacted by Temps' URL
// parser) must spell the same.
func TestCanonCheckURL(t *testing.T) {
	for _, tc := range []struct{ configured, server string }{
		{"https://status.example.com/health?region=eu&api_key=k1&X-Amz-Signature=s1&page=2",
			"https://status.example.com/health?region=eu&api_key=***&X-Amz-Signature=***&page=2"},
		{"https://Issuer.example.com:443?q=a b&token=", "https://issuer.example.com/?q=a+b&token="},
		{"https://example.com/v1/certs", "https://example.com/v1/certs"},
		{"https://example.com/?name=%7Ejo&session_id=x#frag", "https://example.com/?name=%7Ejo&session_id=***#frag"},
	} {
		want := canonCheckURL(tc.server)
		if got := canonCheckURL(tc.configured); got != want {
			t.Errorf("canonCheckURL(%q) = %q, want %q (from the server's %q)", tc.configured, got, want, tc.server)
		}
		if again := canonCheckURL(want); again != want {
			t.Errorf("canonCheckURL is not stable on %q: %q", want, again)
		}
		if masked(want) {
			t.Errorf("%q looks masked", want)
		}
	}
}
