// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const emailDomainAddr = "temps_email_domain.updates"

func emailDomainConfig(f *moreFake, extra string) string {
	return f.config(`
resource "temps_email_domain" "updates" {
  domain = "updates.example.com"
  %s
}`, extra)
}

// A domain registered for a project goes through the project's endpoint,
// which grants it to the project and picks the only active provider.
func TestUnitEmailDomainForProject(t *testing.T) {
	f := newMoreFake(t)
	var id string
	granted := func(want string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			var got []int64
			f.with(func() { got = f.emailGrants(mustID(s.RootModule().Resources[emailDomainAddr].Primary.ID)) })
			if fmt.Sprint(got) != want {
				return fmt.Errorf("domain granted to %v, want %s", got, want)
			}
			return nil
		}
	}
	runEngine(t, []resource.TestStep{
		{
			Config:      emailDomainConfig(f, ""),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`provider_id is required`),
		},
		{
			Config:           emailDomainConfig(f, "project_id = 8"),
			ConfigPlanChecks: emptyPlanAfterApply(),
			Check: resource.ComposeAggregateTestCheckFunc(
				sameID(emailDomainAddr, &id),
				resource.TestCheckResourceAttr(emailDomainAddr, "provider_id", "4"),
				resource.TestCheckResourceAttr(emailDomainAddr, "project_id", "8"),
				granted("[8]"),
				func(*terraform.State) error {
					if b := f.body("POST /api/projects/8/email-domains"); b == nil || b["project_id"] != nil {
						return fmt.Errorf("project create sent %v", b)
					}
					return nil
				},
			),
		},
		// Temps does not say which project a domain was registered for.
		{ResourceName: emailDomainAddr, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"project_id"}},
		{
			// Registering it for the instance instead is another domain.
			Config:           emailDomainConfig(f, "provider_id = 4"),
			ConfigPlanChecks: expectAction(emailDomainAddr, plancheck.ResourceActionReplace),
			Check:            granted("[]"),
		},
	}, func(*terraform.State) error {
		var n int
		f.with(func() { n = f.emailDomainCount() })
		if n != 0 {
			return fmt.Errorf("%d email domains left", n)
		}
		return nil
	})
}
