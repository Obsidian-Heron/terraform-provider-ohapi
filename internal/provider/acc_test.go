package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

// Acceptance tests run against a live dev server: TF_ACC=1 and the env vars scripts/test.sh sets.
// resource.Test skips them without TF_ACC.

type accEnv struct {
	orgA, orgB string
	c          *client.Client
}

func accSetup(t *testing.T) accEnv {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("acceptance tests need TF_ACC=1 and a dev server (scripts/test.sh --acc)")
	}
	for _, name := range []string{"OHAPI_API_URL", "OHAPI_TOKEN", "OHAPI_ORGANIZATION_ID", "OHAPI_DUAL_CONTROL_ORGANIZATION_ID"} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is required for acceptance tests", name)
		}
	}
	c, err := client.New(os.Getenv("OHAPI_API_URL"), os.Getenv("OHAPI_TOKEN"), "acc")
	if err != nil {
		t.Fatal(err)
	}
	return accEnv{orgA: os.Getenv("OHAPI_ORGANIZATION_ID"), orgB: os.Getenv("OHAPI_DUAL_CONTROL_ORGANIZATION_ID"), c: c}
}

// project creates a project over the raw client and deletes it when the test ends. Dual-control
// organizations refuse a project delete, so organization B projects are left for acc-seed --clean.
func (e accEnv) project(t *testing.T, org string) *client.Project {
	t.Helper()
	slug := "acc-" + randHex(t)[:12]
	created, err := e.c.CreateProject(context.Background(), org, "acc "+slug, slug)
	if err != nil {
		t.Fatal(err)
	}
	if org == e.orgA {
		t.Cleanup(func() { _ = e.c.DeleteProject(context.Background(), created.ID, slug) })
	}
	return created
}

const accProvider = "provider \"ohapi\" {}\n"

var accFactories = testFactories

func accSecret(project, env, key, extra string) string {
	return accProvider + secretHCL(project, env, key, extra)
}

// A1: project lifecycle.
func TestAccProject(t *testing.T) {
	e := accSetup(t)
	slug := "acc-" + randHex(t)[:12]
	hcl := func(name string) string {
		return accProvider + fmt.Sprintf("resource \"ohapi_project\" \"p\" {\n organization_id = %q\n name = %q\n slug = %q\n}\n", e.orgA, name, slug)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		CheckDestroy: func(s *terraform.State) error {
			for _, rs := range s.RootModule().Resources {
				if rs.Type != "ohapi_project" {
					continue
				}
				if _, err := e.c.GetProject(context.Background(), rs.Primary.ID); !errors.Is(err, client.ErrNotFound) {
					return fmt.Errorf("project %s still exists: %v", rs.Primary.ID, err)
				}
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: hcl("Acc one"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttrSet("ohapi_project.p", "id"),
					resource.TestCheckResourceAttrSet("ohapi_project.p", "created_at"),
					func(s *terraform.State) error {
						p, err := e.c.GetProject(context.Background(), s.RootModule().Resources["ohapi_project.p"].Primary.ID)
						if err != nil {
							return err
						}
						if len(p.Environments) != 3 {
							return fmt.Errorf("a new project has 3 default environments, saw %d", len(p.Environments))
						}
						return nil
					}),
			},
			{Config: hcl("Acc two"), Check: resource.TestCheckResourceAttr("ohapi_project.p", "name", "Acc two")},
			{ResourceName: "ohapi_project.p", ImportState: true, ImportStateVerify: true},
		},
	})
}

// A2: environment lifecycle; a rename replaces.
func TestAccEnvironment(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	hcl := func(name string) string {
		return accProvider + fmt.Sprintf("resource \"ohapi_environment\" \"e\" {\n project_id = %q\n name = %q\n}\n", p.ID, name)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: hcl("staging"), Check: resource.TestCheckResourceAttr("ohapi_environment.e", "id", p.ID+":staging")},
			{
				Config: hcl("qa"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ohapi_environment.e", plancheck.ResourceActionReplace),
				}},
			},
			{ResourceName: "ohapi_environment.e", ImportState: true, ImportStateId: p.ID + ":qa", ImportStateVerify: true},
		},
	})
}

// A3: version is the drift signal, end to end.
func TestAccSecretVersions(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	hcl := func(extra string) string { return accSecret(p.ID, "development", "A3_KEY", extra) }
	version := func(want string) resource.TestCheckFunc {
		return resource.TestCheckResourceAttr("ohapi_secret.s", "version", want)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: hcl("  value = \"value-one\""), Check: version("1")},
			{Config: hcl("  value = \"value-two\""), Check: version("2")},
			{Config: hcl("  value = \"value-two\"\n  expires_at = \"2031-01-01T00:00:00Z\""), Check: version("2")},
			{Config: hcl("  value = \"value-two\"\n  expires_at = \"2031-01-01T00:00:00Z\"\n  value_type = \"PASSWORD\""), Check: version("3")},
		},
	})
}

// A4: out-of-band drift is planned as an update and applied.
func TestAccSecretDrift(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	hcl := accSecret(p.ID, "development", "A4_KEY", "  value = \"configured-value\"")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: hcl, Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", "1")},
			{
				PreConfig: func() {
					if _, err := e.c.PutSecret(context.Background(), p.ID, "development", "A4_KEY", client.SecretWrite{Value: "changed-elsewhere"}, false); err != nil {
						t.Fatal(err)
					}
				},
				Config: hcl, PlanOnly: true, ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ohapi_secret.s", plancheck.ResourceActionUpdate),
				}},
			},
			{
				Config: hcl,
				Check:  resource.TestCheckResourceAttr("ohapi_secret.s", "version", "3"),
			},
		},
	})
}

// A5: a write-only value never reaches the state file.
func TestAccSecretWriteOnly(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	sentinel := "wo-" + randHex(t)
	// The harness makes its working directory under the temp dir; point that at a directory this test
	// owns so the raw terraform.tfstate bytes can be read.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	hcl := func(version int) string {
		return accSecret(p.ID, "development", "A5_KEY", fmt.Sprintf("  value_wo = %q\n  value_wo_version = %d", sentinel, version))
	}
	noSentinel := func(*terraform.State) error {
		escaped, _ := json.Marshal(sentinel)
		needles := []string{sentinel, base64.StdEncoding.EncodeToString([]byte(sentinel)), string(escaped)}
		found := 0
		err := filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "terraform.tfstate" {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			found++
			if !strings.Contains(string(raw), "A5_KEY") {
				return errors.New("control failed: the state file does not hold the resource, so the search proves nothing")
			}
			for _, needle := range needles {
				if strings.Contains(string(raw), needle) {
					return errors.New("the write-only value is in the state file")
				}
			}
			return nil
		})
		if err == nil && found == 0 {
			err = errors.New("no terraform.tfstate found to inspect")
		}
		return err
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: hcl(1), Check: resource.ComposeTestCheckFunc(resource.TestCheckResourceAttr("ohapi_secret.s", "version", "1"), noSentinel)},
			{Config: hcl(2), Check: resource.ComposeTestCheckFunc(resource.TestCheckResourceAttr("ohapi_secret.s", "version", "2"), noSentinel)},
		},
	})
}

// A6: production needs confirm_production, on write and on destroy.
func TestAccSecretProduction(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{
				Config:      accSecret(p.ID, "production", "A6_KEY", "  value = \"prod-value\""),
				ExpectError: regexp.MustCompile(`Writes to production require\s+confirmProduction`),
			},
			{
				Config: accSecret(p.ID, "production", "A6_KEY", "  value = \"prod-value\"\n  confirm_production = true"),
				Check:  resource.TestCheckResourceAttr("ohapi_secret.s", "version", "1"),
			},
		},
	})
}

// A7 (create half): under dual control a production create is queued. Approval is impossible over
// the API, so convergence after approval is unit-tested (T2b, T3). The update half is
// TestAccSecretDualControlUpdate, on a secret scripts/acc-seed.mts writes directly.
func TestAccSecretDualControlCreate(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgB)

	// The change-request endpoint reports a queued write.
	_, err := e.c.CreateSecret(context.Background(), p.ID, "production", "A7_RAW", client.SecretWrite{Value: "queued-value"}, true)
	var pending *client.Pending
	if !errors.As(err, &pending) {
		t.Fatalf("expected a 202, got %v", err)
	}
	cr, err := e.c.GetChangeRequest(context.Background(), pending.ChangeRequestID)
	if err != nil || cr.Status != "PENDING" {
		t.Fatalf("the change request must be readable and PENDING: %+v %v", cr, err)
	}

	hcl := accSecret(p.ID, "production", "A7_KEY", "  value = \"queued-value\"\n  confirm_production = true")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: hcl, ExpectError: regexp.MustCompile(`(?s)change request\s+c\S+.*terraform\s+import`)},
			{Config: hcl, PlanOnly: true, ExpectNonEmptyPlan: true},
			{Config: accProvider},
		},
	})
	if _, err := e.c.GetSecret(context.Background(), p.ID, "production", "A7_KEY"); !errors.Is(err, client.ErrNotFound) {
		t.Fatalf("nothing may be live while the request is pending: %v", err)
	}
}

// A7 (update half): import the live production secret that acc-seed wrote in the dual-control
// organization, change its value, and watch the 202 path: state keeps the prior version, the next
// plan is empty, nothing live changed.
func TestAccSecretDualControlUpdate(t *testing.T) {
	e := accSetup(t)
	projectID := os.Getenv("OHAPI_DUAL_CONTROL_PROJECT_ID")
	if projectID == "" {
		t.Fatal("OHAPI_DUAL_CONTROL_PROJECT_ID is required (npm run acc:seed prints it)")
	}
	const key = "A7_LIVE"
	ctx := context.Background()
	hcl := func(value string) string {
		return accSecret(projectID, "production", key, fmt.Sprintf("  value = %q\n  confirm_production = true", value))
	}
	live, err := e.c.GetSecret(ctx, projectID, "production", key)
	if err != nil {
		t.Fatalf("the seeded secret must be live: %v", err)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{
				ResourceName: "ohapi_secret.s", Config: hcl("changed-by-terraform"), ImportState: true, ImportStatePersist: true,
				ImportStateId: projectID + ":production:" + key,
			},
			// The import has no value, so the first apply sends one, and dual control queues it.
			{Config: hcl("changed-by-terraform"), ExpectError: regexp.MustCompile(`queued\s+this\s+change\s+for\s+approval`)},
			// The configured bytes sit in state with a marker, so the plan is empty and no second request is filed.
			{Config: hcl("changed-by-terraform"), PlanOnly: true},
			// State keeps the prior version: the new bytes are not live.
			{Config: hcl("changed-by-terraform"), Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", fmt.Sprint(live.Version))},
			{
				// A direct request is the only way to get a change request id in this test. Drive Read's
				// PENDING branch with it against the live server and check the warning it returns.
				PreConfig: func() {
					_, err := e.c.PutSecret(ctx, projectID, "production", key, client.SecretWrite{Value: "pending-probe"}, true)
					var pending *client.Pending
					if !errors.As(err, &pending) {
						t.Fatalf("expected a 202, got %v", err)
					}
					prior := priorModel(&fProject{ID: projectID}, "production", key, live.Version)
					res, err := reconcileSecret(ctx, e.c, prior, &pendingMarker{ChangeRequestID: pending.ChangeRequestID, BaseVersion: live.Version})
					if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], pending.ChangeRequestID) ||
						!strings.Contains(res.Warnings[0], "awaiting approval") {
						t.Fatalf("a PENDING change request must warn: %+v %v", res, err)
					}
					if res.State.Version.ValueInt64() != live.Version || res.Marker == nil || res.Marker.BaseVersion != live.Version {
						t.Fatalf("PENDING must keep the prior version and the marker: %+v", res)
					}
				},
				// Dual control refuses a destroy, so drop the resource from state instead of deleting it.
				Config: accProvider + "removed {\n  from = ohapi_secret.s\n  lifecycle {\n    destroy = false\n  }\n}\n",
			},
		},
	})
	after, err := e.c.GetSecret(ctx, projectID, "production", key)
	if err != nil || after.Version != live.Version {
		t.Fatalf("nothing may be live while the request is pending: %+v %v", after, err)
	}
	if v, err := e.c.GetSecretValue(ctx, projectID, "production", key); err != nil || v.Value != "seeded-live-value" {
		t.Fatalf("the live value must be the seeded one: %v", err)
	}
}

// A8: a 409 names terraform import.
func TestAccSecretConflict(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{{
			PreConfig: func() {
				if _, err := e.c.PutSecret(context.Background(), p.ID, "development", "A8_KEY", client.SecretWrite{Value: "already-here"}, false); err != nil {
					t.Fatal(err)
				}
			},
			Config:      accSecret(p.ID, "development", "A8_KEY", "  value = \"mine-mine\""),
			ExpectError: regexp.MustCompile(`terraform\s+import`),
		}},
	})
}

// A9: import ignores the write-only attributes.
func TestAccSecretImport(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{
			{Config: accSecret(p.ID, "development", "A9_KEY", "  value = \"import-me-1\"")},
			{
				ResourceName: "ohapi_secret.s", ImportState: true, ImportStateVerify: true,
				ImportStateId:           p.ID + ":development:A9_KEY",
				ImportStateVerifyIgnore: []string{"value", "value_wo", "value_wo_version", "confirm_production", "note"},
			},
		},
	})
}

// A10: data sources.
func TestAccDataSources(t *testing.T) {
	e := accSetup(t)
	p := e.project(t, e.orgA)
	for key, value := range map[string]string{"A10_BASE": "base", "A10_REF": "${A10_BASE}-suffix"} {
		if _, err := e.c.PutSecret(context.Background(), p.ID, "development", key, client.SecretWrite{Value: value}, false); err != nil {
			t.Fatal(err)
		}
	}
	hcl := accProvider + fmt.Sprintf(`
data "ohapi_organizations" "all" {}
data "ohapi_organization" "a" { slug = "acc-seed-a" }
data "ohapi_project" "p" {
  organization_id = data.ohapi_organization.a.id
  slug            = %q
}
data "ohapi_secret_value" "ref" {
  project_id  = data.ohapi_project.p.id
  environment = "development"
  key         = "A10_REF"
}
`, p.Slug)
	hasOrg := func(id string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			attrs := s.RootModule().Resources["data.ohapi_organizations.all"].Primary.Attributes
			for k, v := range attrs {
				if strings.HasSuffix(k, ".id") && strings.HasPrefix(k, "organizations.") && v == id {
					return nil
				}
			}
			return fmt.Errorf("organization %s not listed", id)
		}
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accFactories,
		Steps: []resource.TestStep{{
			Config: hcl,
			Check: resource.ComposeTestCheckFunc(
				hasOrg(e.orgA), hasOrg(e.orgB),
				resource.TestCheckResourceAttr("data.ohapi_organization.a", "id", e.orgA),
				resource.TestCheckResourceAttr("data.ohapi_project.p", "id", p.ID),
				resource.TestCheckResourceAttr("data.ohapi_secret_value.ref", "value", "base-suffix"),
				resource.TestCheckResourceAttr("data.ohapi_secret_value.ref", "is_reference", "true"),
			),
		}},
	})
}
