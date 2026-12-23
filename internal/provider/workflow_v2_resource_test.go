// Copyright (c) terraform-provider-hubspot authors
// SPDX-License-Identifier: MPL-2.0

package provider_test

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// workflowV2Config lists its actions out of id order on purpose: HubSpot
// returns them sorted, which must not show as drift.
func workflowV2Config(baseURL, name, code string, enabled bool) string {
	return providerConfig(baseURL) + fmt.Sprintf(`
resource "hubspot_workflow_v2" "test" {
  name    = %q
  enabled = %t

  definition_json = jsonencode({
    triggerCriteria = {
      objectTypeId = "0-5"
      runSettings  = { runBehavior = "EVERY_TIME" }
      triggers     = [{ triggerTypeIdentifier = "e_manual_trigger" }]
    }
    startActionId = "2"
    actions = [
      { id = "2", type = "CUSTOM_CODE", actionTypeId = "0-32", nextId = "1" },
      { id = "1", type = "SINGLE_CONNECTION", actionTypeId = "0-5", fields = {} },
    ]
    actionConfigurations = {
      "2" = { type = "CUSTOM_CODE", runtime = "NODE24X", secrets = ["TOKEN"], sourceCode = %q }
    }
  })
}
`, name, enabled, code)
}

func TestAccWorkflowV2_lifecycle(t *testing.T) {
	f, srv := newFakeHubSpot(t)
	f.setWorkflowsV2(func(w *fakeWorkflowsV2) { w.pendingChecks = 1 })
	const addr = "hubspot_workflow_v2.test"
	emptyPlan := resource.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			flow := f.workflowV2("9001")
			if flow["archived"] != true || flow["published"] != false {
				return fmt.Errorf("want archived and unpublished, got archived=%v published=%v", flow["archived"], flow["published"])
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config:           workflowV2Config(srv.URL, "Close", "v1", false),
				ConfigPlanChecks: emptyPlan,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("id"), knownvalue.StringExact("9001")),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("enabled"), knownvalue.Bool(false)),
				},
			},
			{ // publish
				Config:           workflowV2Config(srv.URL, "Close", "v1", true),
				ConfigPlanChecks: emptyPlan,
				Check: func(*terraform.State) error {
					if f.workflowV2("9001")["published"] != true {
						return fmt.Errorf("workflow was not published")
					}
					return nil
				},
			},
			{ // edit code and rename while published
				Config:           workflowV2Config(srv.URL, "Close 2", "v2", true),
				ConfigPlanChecks: emptyPlan,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("revision_number"), knownvalue.Int64Exact(3)),
				},
			},
			{ // unpublish
				Config:           workflowV2Config(srv.URL, "Close 2", "v2", false),
				ConfigPlanChecks: emptyPlan,
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"definition_json"},
			},
		},
	})
}

// A failed publish must keep the created workflow in state, so it is not
// orphaned and duplicated by the next apply.
func TestAccWorkflowV2_publishFailure(t *testing.T) {
	f, srv := newFakeHubSpot(t)
	f.setWorkflowsV2(func(w *fakeWorkflowsV2) { w.failPublish = true })

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      workflowV2Config(srv.URL, "Close", "v1", true),
				ExpectError: regexp.MustCompile(`(?s)Unable to publish.*VALIDATION_FAILED`),
			},
		},
	})
	if f.workflowV2("9001")["archived"] != true {
		t.Fatal("the failed workflow was not tracked and cleaned up")
	}
}

func TestAccWorkflowV2_archiveDenied(t *testing.T) {
	f, srv := newFakeHubSpot(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				PreConfig: func() { f.setWorkflowsV2(func(w *fakeWorkflowsV2) { w.denyArchive = true }) },
				Config:    workflowV2Config(srv.URL, "Close", "v1", false),
			},
			{
				Config:      providerConfig(srv.URL),
				ExpectError: regexp.MustCompile(`(?s)workflows.*delete`),
			},
			{ // let the test's own destroy succeed
				PreConfig: func() { f.setWorkflowsV2(func(w *fakeWorkflowsV2) { w.denyArchive = false }) },
				Config:    providerConfig(srv.URL),
			},
		},
	})
}

// A workflow removed outside Terraform, whether archived or gone, is planned
// for re-creation.
func TestAccWorkflowV2_disappears(t *testing.T) {
	for name, remove := range map[string]func(*fakeWorkflowsV2){
		"archived": func(w *fakeWorkflowsV2) { w.flows["9001"]["archived"] = true },
		"gone":     func(w *fakeWorkflowsV2) { delete(w.flows, "9001") },
	} {
		t.Run(name, func(t *testing.T) {
			f, srv := newFakeHubSpot(t)
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: workflowV2Config(srv.URL, "Vanishing", "v1", false)},
					{
						PreConfig:          func() { f.setWorkflowsV2(remove) },
						RefreshState:       true,
						ExpectNonEmptyPlan: true,
					},
				},
			})
		})
	}
}
