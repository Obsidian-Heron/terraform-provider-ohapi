package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

type terraformState = terraform.State

func init() { pollInterval = time.Millisecond }

var testFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"ohapi": providerserver.NewProtocol6WithError(New("test")()),
}

func cfg(f *fakeOhapi, timeout, body string) string {
	return fmt.Sprintf("provider \"ohapi\" {\n  api_url = %q\n  token = %q\n  change_request_timeout = %q\n}\n%s", f.srv.URL, f.token, timeout, body)
}

func secretHCL(project, env, key, extra string) string {
	return fmt.Sprintf("resource \"ohapi_secret\" \"s\" {\n  project_id = %q\n  environment = %q\n  key = %q\n%s\n}\n", project, env, key, extra)
}

func naiveHCL(project, env, key, value string) string {
	return fmt.Sprintf("provider \"naive\" {}\nresource \"naive_secret\" \"s\" {\n  project_id = %q\n  environment = %q\n  key = %q\n  value = %q\n}\n", project, env, key, value)
}

func randHex(t *testing.T) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func onlyCR(t *testing.T, f *fakeOhapi) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.crs) != 1 {
		t.Fatalf("expected exactly one change request, found %d", len(f.crs))
	}
	for id := range f.crs {
		return id
	}
	return ""
}

func testClient(t *testing.T, f *fakeOhapi) *client.Client {
	c, err := client.New(f.srv.URL, f.token, "test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func priorModel(p *fProject, env, key string, version int64) secretModel {
	return secretModel{
		ProjectID: types.StringValue(p.ID), Environment: types.StringValue(env), Key: types.StringValue(key),
		Value: types.StringValue("configured"), ValueWOVersion: types.Int64Null(), Version: types.Int64Value(version),
		ValueType: types.StringValue("STRING"),
	}
}

// T1: a Read on 404 removes the resource. Control: a Read that surfaces the 404 as an error
// keeps a deleted secret in state forever.
func TestT1ReadNotFoundRemoves(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	prior := priorModel(p, "development", "GONE", 1)
	res, err := reconcileSecret(context.Background(), testClient(t, f), prior, nil)
	if err != nil || !res.Remove {
		t.Fatalf("404 must remove from state: %+v %v", res, err)
	}

	naive := func() (secretModel, error) { // returns the 404 as an error; Terraform keeps the prior state
		_, err := testClient(t, f).GetSecret(context.Background(), p.ID, "development", "GONE")
		return prior, err
	}
	state, err := naive()
	if err == nil || state.Version.ValueInt64() != 1 || state.Value.IsNull() {
		t.Fatal("control failed: the naive Read should leave a deleted secret in state")
	}
}

// T1 through Terraform: a secret deleted out of band drops out of state on refresh, so the next plan
// creates it again. A Read that ignored res.Remove would keep it and plan nothing.
func TestUnitT1RefreshRemovesDeleted(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := cfg(f, "0s", secretHCL(p.ID, "development", "GONE", "  value = \"v1\""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body},
			{
				PreConfig: func() { f.mu.Lock(); delete(f.secrets, p.ID+"/development/GONE"); f.mu.Unlock() },
				Config:    body, PlanOnly: true, ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ohapi_secret.s", plancheck.ResourceActionCreate),
				}},
			},
		},
	})
}

// T2: a changed remote version nulls value (or value_wo_version). Control: the naive copy keeps it.
func TestT2DriftNullsValue(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	f.put(p, "development", "K", "a")
	prior := priorModel(p, "development", "K", 1)

	f.put(p, "development", "K", "changed out of band") // version 2
	res, err := reconcileSecret(context.Background(), testClient(t, f), prior, nil)
	if err != nil || !res.State.Value.IsNull() || res.State.Version.ValueInt64() != 2 {
		t.Fatalf("drift must null value and store the new version: %+v %v", res.State, err)
	}

	wo := priorModel(p, "development", "K", 1)
	wo.Value, wo.ValueWOVersion = types.StringNull(), types.Int64Value(3)
	res, _ = reconcileSecret(context.Background(), testClient(t, f), wo, nil)
	if !res.State.ValueWOVersion.IsNull() {
		t.Fatal("drift must null value_wo_version when value_wo is in use")
	}

	same := priorModel(p, "development", "K", 2)
	res, _ = reconcileSecret(context.Background(), testClient(t, f), same, nil)
	if res.State.Value.IsNull() {
		t.Fatal("no drift must keep value")
	}
	if f.valueHits != 0 {
		t.Fatal("Read must never call /value")
	}

	// Control: the naive Read copies metadata and leaves value intact; state equals prior.
	meta, _ := testClient(t, f).GetSecret(context.Background(), p.ID, "development", "K")
	naive := prior
	applyMeta(&naive, meta)
	if naive.Value.IsNull() {
		t.Fatal("control failed: the naive Read should silently accept the out-of-band change")
	}
}

// naiveAppliedMeansOurs is the rejected Read: an APPLIED change request is taken as proof that the
// stored bytes are ours, with no base_version check.
func naiveAppliedMeansOurs(ctx context.Context, t *testing.T, c *client.Client, prior secretModel, m *pendingMarker) secretModel {
	t.Helper()
	meta, err := c.GetSecret(ctx, prior.ProjectID.ValueString(), prior.Environment.ValueString(), prior.Key.ValueString())
	if err != nil {
		t.Fatal(err)
	}
	cr, err := c.GetChangeRequest(ctx, m.ChangeRequestID)
	if err != nil {
		t.Fatal(err)
	}
	next := prior
	applyMeta(&next, meta)
	if cr.Status != "APPLIED" {
		nullWrite(&next)
	}
	return next
}

// T2b: the private-state path, all five branches.
func TestT2bPendingMarkerBranches(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, status string, bumps int) (*fakeOhapi, *fProject, secretModel, *pendingMarker) {
		f := newFake(t)
		p := f.addProject("app")
		for i := 0; i < 3; i++ {
			f.put(p, "production", "K", "v") // version 3
		}
		f.failValuePath = true
		id := "cchange" + status
		f.crs[id] = &fCR{ID: id, Status: status}
		for i := 0; i < bumps; i++ {
			f.put(p, "production", "K", "next")
		}
		return f, p, priorModel(p, "production", "K", 3), &pendingMarker{ChangeRequestID: id, BaseVersion: 3}
	}

	t.Run("APPLIED and one ahead keeps value, clears marker", func(t *testing.T) {
		f, p, prior, m := setup(t, "APPLIED", 1)
		res, err := reconcileSecret(ctx, testClient(t, f), prior, m)
		if err != nil || res.State.Value.IsNull() || res.State.Version.ValueInt64() != 4 || res.Marker != nil {
			t.Fatalf("%+v %v", res, err)
		}
		_ = p
	})
	t.Run("APPLIED and two ahead nulls value, never calls /value", func(t *testing.T) {
		f, p, prior, m := setup(t, "APPLIED", 2)
		res, err := reconcileSecret(ctx, testClient(t, f), prior, m)
		if err != nil || !res.State.Value.IsNull() || res.Marker != nil {
			t.Fatalf("two ahead is ours and somebody else's: %+v %v", res, err)
		}
		if f.valueHits != 0 {
			t.Fatal("Read must not touch /value")
		}
		// Control: the naive "APPLIED means ours" Read keeps value while the stored bytes differ.
		naive := naiveAppliedMeansOurs(ctx, t, testClient(t, f), prior, m)
		if naive.Value.IsNull() || f.secret(p, "production", "K").Value == "configured" {
			t.Fatal("control failed: the naive Read keeps value while the stored bytes differ")
		}
	})
	t.Run("PENDING advances base_version, keeps value, warns", func(t *testing.T) {
		f, _, prior, m := setup(t, "PENDING", 3) // version 6
		res, err := reconcileSecret(ctx, testClient(t, f), prior, m)
		if err != nil || res.State.Value.IsNull() || res.Marker == nil || res.Marker.BaseVersion != 6 || len(res.Warnings) != 1 {
			t.Fatalf("%+v %v", res, err)
		}
		if res.State.Version.ValueInt64() != 3 {
			t.Fatal("PENDING leaves the state as it was")
		}
		if !strings.Contains(res.Warnings[0], m.ChangeRequestID) || !strings.Contains(res.Warnings[0], "awaiting approval") {
			t.Fatalf("the PENDING warning must name the change request and say it is awaiting approval: %q", res.Warnings[0])
		}
	})
	t.Run("REJECTED nulls value and quotes the note", func(t *testing.T) {
		f, _, prior, m := setup(t, "REJECTED", 0)
		f.resolve(m.ChangeRequestID, "REJECTED", "not today")
		res, err := reconcileSecret(ctx, testClient(t, f), prior, m)
		if err != nil || !res.State.Value.IsNull() || res.Marker != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "not today") {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("an unknown status is an error", func(t *testing.T) {
		f, _, prior, m := setup(t, "WHATEVER", 0)
		if _, err := reconcileSecret(ctx, testClient(t, f), prior, m); err == nil {
			t.Fatal("an unknown status must be an error")
		}
	})
}

// T3: the 202 policy, driven through Terraform.
func TestUnitT3CreateQueuedLeavesNoState(t *testing.T) {
	f := newFake(t)
	f.dualControl = true
	p := f.addProject("app")
	body := secretHCL(p.ID, "production", "K", "  value = \"v1\"\n  confirm_production = true")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: cfg(f, "0s", body), ExpectError: regexp.MustCompile(`(?s)change request\s+c\S+.*terraform\s+import`)},
			{Config: cfg(f, "0s", body), PlanOnly: true, ExpectNonEmptyPlan: true},
			// State is null, not tainted: removing the resource from config destroys nothing, so no
			// DELETE is sent. A tainted resource would be deleted here.
			{Config: cfg(f, "0s", ""), Check: func(*terraformState) error {
				if n := f.count("DELETE", "/api/v1/projects"); n != 0 {
					return fmt.Errorf("a failed Create must leave no state to destroy, saw %d DELETE", n)
				}
				return nil
			}},
		},
	})
	if f.secret(p, "production", "K") != nil {
		t.Fatal("nothing may be live while the change request is pending")
	}
	// Control: the naive Create saves the plan on a 202, so state holds an id for a secret that is
	// not live. Driven through Terraform on the fixture provider.
	nf := newFake(t)
	nf.dualControl = true
	np := nf.addProject("app")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: naiveFactories(testClient(t, nf)),
		Steps: []resource.TestStep{{
			Config: naiveHCL(np.ID, "production", "K", "v1"),
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttrSet("naive_secret.s", "id"),
				func(*terraformState) error {
					if nf.secret(np, "production", "K") != nil {
						return errors.New("control failed: nothing may be live behind the saved id")
					}
					return nil
				}),
		}},
	})
}

func TestUnitT3UpdateQueuedConverges(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := func(v string) string {
		return cfg(f, "0s", secretHCL(p.ID, "production", "K", fmt.Sprintf("  value = %q\n  confirm_production = true", v)))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body("v1"), Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", "1")},
			{PreConfig: func() { f.dualControl = true }, Config: body("v2"), ExpectError: regexp.MustCompile(`queued this change for approval`)},
			// The configured bytes sit in state with a marker: a clean plan, and no second request.
			{Config: body("v2"), PlanOnly: true},
			// Still PENDING: the state keeps the prior version, and the plan stays empty.
			{Config: body("v2"), Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", "1")},
			{PreConfig: func() { f.approve(onlyCR(t, f)) }, Config: body("v2"), PlanOnly: true},
			{
				PreConfig: func() { f.dualControl = false }, Config: body("v2"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("ohapi_secret.s", "version", "2"),
					func(*terraformState) error {
						if got := f.secret(p, "production", "K").Value; got != "v2" {
							return fmt.Errorf("stored value %q", got)
						}
						if n := len(f.requestsMatching("PUT", "/secrets/K")); n != 1 {
							return fmt.Errorf("expected exactly 1 PUT (the queued one; the create is a POST), saw %d", n)
						}
						return nil
					}),
			},
		},
	})
	// Control: a stub Update that returns the prior state on a 202 keeps no marker, so the next apply
	// sees the same diff and files a second change request. Driven through Terraform.
	f2 := newFake(t)
	p2 := f2.addProject("app")
	naive := func(v string) string { return naiveHCL(p2.ID, "production", "K", v) }
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: naiveFactories(testClient(t, f2)),
		Steps: []resource.TestStep{
			{Config: naive("v1")},
			{PreConfig: func() { f2.dualControl = true }, Config: naive("v2"), ExpectError: regexp.MustCompile(`change request`)},
			{Config: naive("v2"), ExpectError: regexp.MustCompile(`change request`)},
		},
	})
	if n := len(f2.crs); n != 2 {
		t.Fatalf("control failed: re-applying a stub that keeps no marker must file a second change request, filed %d", n)
	}
}

func TestUnitT3PollingConverges(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := func(v string) string {
		return cfg(f, "20s", secretHCL(p.ID, "production", "K", fmt.Sprintf("  value = %q\n  confirm_production = true", v)))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body("v1")},
			{
				PreConfig: func() { f.dualControl = true; f.crStatusSeq = []string{"PENDING", "PENDING", "APPLIED"} },
				Config:    body("v2"), Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", "2"),
			},
			{
				PreConfig: func() { f.crStatusSeq = []string{"REJECTED"}; f.crPolls = 0 },
				Config:    body("v3"), ExpectError: regexp.MustCompile(`was rejected`),
			},
			{
				PreConfig: func() { f.crStatusSeq = []string{"WHATEVER"}; f.crPolls = 0 },
				Config:    body("v3"), ExpectError: regexp.MustCompile(`unexpected status`),
			},
			{PreConfig: func() { f.dualControl = false; f.crStatusSeq = nil }, Config: body("v2"), PlanOnly: true},
		},
	})
}

// T3b: a PATCH answered 202 goes through the same policy as a PUT.
func TestUnitT3bPatchQueued(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := func(exp string) string {
		return cfg(f, "0s", secretHCL(p.ID, "production", "K", "  value = \"v1\"\n  confirm_production = true\n  expires_at = \""+exp+"\""))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body("2030-01-01T00:00:00Z")},
			{PreConfig: func() { f.dualControl = true }, Config: body("2031-01-01T00:00:00Z"), ExpectError: regexp.MustCompile(`queued this change for approval`)},
			{Config: body("2031-01-01T00:00:00Z"), PlanOnly: true},
			{
				PreConfig: func() {
					s := f.secret(p, "production", "K")
					if s == nil || s.ExpiresAt == nil || *s.ExpiresAt != "2030-01-01T00:00:00Z" {
						t.Errorf("a queued PATCH must not change the fake's expiresAt: %+v", s)
					}
					f.dualControl = false
				},
				Config: body("2030-01-01T00:00:00Z"), PlanOnly: true, ExpectNonEmptyPlan: true,
			},
		},
	})
	if len(f.requestsMatching("PUT", "/secrets/K")) != 0 {
		t.Fatal("a metadata change must be a PATCH, never a PUT")
	}
}

// T3c: another member's pending change is surfaced verbatim, once.
func TestUnitT3cAnotherMembersChange(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := func(v string) string {
		return cfg(f, "0s", secretHCL(p.ID, "development", "K", fmt.Sprintf("  value = %q", v)))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body("v1")},
			{
				PreConfig: func() {
					f.putError = "Another member's change to K is awaiting approval — ask them or an admin to cancel it first"
				},
				Config:      body("v2"),
				ExpectError: regexp.MustCompile(`(?s)Another member's change to K.*Do not retry; ask them or an admin to cancel it first`),
			},
			{PreConfig: func() { f.putError = "" }, Config: body("v1"), PlanOnly: true},
		},
	})
	if n := len(f.requestsMatching("PUT", "/secrets/K")); n != 1 {
		t.Fatalf("exactly one PUT for the refused update, saw %d", n)
	}
}

// T4: destroy sends x-confirm-destroy from state. Control: no header is a 422.
func TestUnitT4ConfirmDestroy(t *testing.T) {
	f := newFake(t)
	org := "corg00000000000000000001"
	hcl := fmt.Sprintf("resource \"ohapi_project\" \"p\" {\n organization_id = %q\n name = \"App\"\n slug = \"destroy-me\"\n}\n"+
		"resource \"ohapi_environment\" \"e\" {\n project_id = ohapi_project.p.id\n name = \"qa\"\n}\n", org)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps:                    []resource.TestStep{{Config: cfg(f, "0s", hcl)}},
	})
	del := f.requestsMatching("DELETE", "/environments/qa")
	if len(del) != 1 || del[0].Header.Get("x-confirm-destroy") != "qa" {
		t.Fatalf("environment delete must carry x-confirm-destroy: qa, got %+v", del)
	}
	pdel := f.requestsMatching("DELETE", "")
	var sent string
	for _, r := range pdel {
		if !strings.Contains(r.Path, "environments") {
			sent = r.Header.Get("x-confirm-destroy")
		}
	}
	if sent != "destroy-me" {
		t.Fatalf("project delete must carry the slug, got %q", sent)
	}
	// Control: the naive delete with no header is refused.
	p := f.addProject("naive")
	c := testClient(t, f)
	path, _ := client.Path("projects", p.ID)
	err := c.Do(context.Background(), "DELETE", path, nil, nil, nil)
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 422 {
		t.Fatalf("control failed: a delete without the header must be 422, got %v", err)
	}
}

// T5 and T9: headers and which verb each kind of change uses.
func TestUnitT5T9VerbsAndHeaders(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	dev := func(extra string) string {
		return cfg(f, "0s", secretHCL(p.ID, "development", "K", "  value = \"v1\"\n"+extra))
	}
	puts := func() int { return len(f.requestsMatching("PUT", "/secrets/K")) }
	patches := func() int { return len(f.requestsMatching("PATCH", "/secrets/K")) }
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: dev(""), Check: func(*terraformState) error {
				for _, r := range f.requests {
					if r.Header.Get("x-confirm-production") != "" {
						return errors.New("confirm_production=false must send no header")
					}
				}
				return nil
			}},
			{Config: dev("  rotation_due_at = \"2030-01-01T00:00:00Z\""), Check: func(*terraformState) error {
				if patches() != 1 || puts() != 0 {
					return fmt.Errorf("a date change must be one PATCH and no PUT (patches=%d puts=%d)", patches(), puts())
				}
				if s := f.secret(p, "development", "K"); s.Version != 1 {
					return fmt.Errorf("a metadata write must not bump version, got %d", s.Version)
				}
				return nil
			}},
			{Config: dev("  rotation_due_at = \"2030-01-01T00:00:00Z\"\n  note = \"hello\""), Check: func(*terraformState) error {
				if patches() != 1 || puts() != 0 {
					return errors.New("a note-only change must issue no request")
				}
				return nil
			}},
			{Config: strings.Replace(dev("  rotation_due_at = \"2030-01-01T00:00:00Z\"\n  note = \"hello\""), `"v1"`, `"v2"`, 1), Check: func(*terraformState) error {
				if puts() != 1 {
					return fmt.Errorf("a value change must be a PUT, saw %d", puts())
				}
				return nil
			}},
		},
	})

	// T5: confirm_production = true sends the header on create, update and destroy.
	f2 := newFake(t)
	p2 := f2.addProject("app")
	prod := func(v string) string {
		return cfg(f2, "0s", secretHCL(p2.ID, "production", "K", fmt.Sprintf("  value = %q\n  confirm_production = true", v)))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps:                    []resource.TestStep{{Config: prod("a")}, {Config: prod("b")}},
	})
	for _, r := range f2.requests {
		if (r.Method == "POST" || r.Method == "PUT" || r.Method == "DELETE") && strings.Contains(r.Path, "/secrets") && r.Header.Get("x-confirm-production") != "true" {
			t.Fatalf("%s %s must carry x-confirm-production: true", r.Method, r.Path)
		}
	}
}

// T8 (provider level): a non-loopback http api_url is a Configure error and makes no request.
func TestUnitT8ConfigureRefusesEvilHost(t *testing.T) {
	f := newFake(t)
	for _, bad := range []string{"http://127.0.0.1.evil.com", "http://localhost.evil.com", "http://ohapi.dev", ""} {
		hcl := fmt.Sprintf("provider \"ohapi\" {\n api_url = %q\n token = \"tok\"\n}\ndata \"ohapi_organizations\" \"all\" {}\n", bad)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testFactories,
			Steps:                    []resource.TestStep{{Config: hcl, ExpectError: regexp.MustCompile(`api_url`)}},
		})
	}
	if len(f.requests) != 0 {
		t.Fatal("no request may be made for a refused api_url")
	}
}

// T10: values and the token stay out of logs, diagnostics and error strings.
func TestT10ValuesStayOutOfLogs(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	sentinel := "SENTINEL-" + randHex(t)
	var sink strings.Builder
	ctx := tflogtest.RootLogger(context.Background(), &sink)
	c := testClient(t, f)

	if _, err := c.PutSecret(ctx, p.ID, "development", "K", client.SecretWrite{Value: sentinel}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSecretValue(ctx, p.ID, "development", "K"); err != nil {
		t.Fatal(err)
	}
	var errs []string
	_, err := c.PutSecret(ctx, p.ID, "production", "K", client.SecretWrite{Value: sentinel}, false) // 422
	if err == nil {
		t.Fatal("expected a 422")
	}
	errs = append(errs, err.Error())
	f.putError = "Value does not match the required format"
	_, err = c.PutSecret(ctx, p.ID, "development", "K", client.SecretWrite{Value: sentinel}, false)
	errs = append(errs, err.Error())
	_, err = c.GetSecret(ctx, p.ID, "development", "NOPE")
	errs = append(errs, err.Error())

	var diags diag.Diagnostics
	addAPIError(&diags, "x", errors.New(errs[0]))
	var diagText strings.Builder
	for _, d := range diags {
		diagText.WriteString(d.Summary() + " " + d.Detail())
	}
	for _, text := range append(errs, sink.String(), diagText.String()) {
		if strings.Contains(text, sentinel) || strings.Contains(text, f.token) {
			t.Fatalf("a secret leaked into: %q", text)
		}
	}
	// Control: a client that debug-logs the raw response body puts the sentinel in its sink.
	var naive strings.Builder
	nctx := tflogtest.RootLogger(context.Background(), &naive)
	hc := &http.Client{Transport: loggingTransport{ctx: nctx, base: http.DefaultTransport}}
	valuePath, _ := client.Path("projects", p.ID, "environments", "development", "secrets", "K", "value")
	req, _ := http.NewRequest("GET", f.srv.URL+valuePath, nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(naive.String(), sentinel) {
		t.Fatal("control failed: the body-logging client should have recorded the sentinel")
	}
	// The real client, driven through the same /value call, left neither the sentinel nor the token.
	if strings.Contains(sink.String(), sentinel) || strings.Contains(sink.String(), f.token) {
		t.Fatal("the real client's sink holds a secret")
	}
}

// T11: a JSON secret that already exists is imported into a config that omits value_type. The
// type must stay JSON (no schema default, UseStateForUnknown). Control: a STRING default would
// send STRING, and a type change is a PUT that appends a version.
func TestUnitT11ImportKeepsValueType(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	f.put(p, "development", "J", `{"a":1}`).ValueType = "JSON"
	body := cfg(f, "0s", secretHCL(p.ID, "development", "J", "  value = \"{\\\"a\\\":1}\""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{
				ResourceName: "ohapi_secret.s", Config: body, ImportState: true, ImportStatePersist: true,
				ImportStateId: p.ID + ":development:J",
			},
			{
				// The plan is not empty (value is unknown after an import), but the type is not in it.
				Config: body,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ohapi_secret.s", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("ohapi_secret.s", tfjsonpath.New("value_type"), knownvalue.StringExact("JSON")),
				}},
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("ohapi_secret.s", "value_type", "JSON"),
					func(*terraformState) error {
						puts := f.requestsMatching("PUT", "/secrets/J")
						if len(puts) != 1 || !strings.Contains(puts[0].Body, `"valueType":"JSON"`) {
							return fmt.Errorf("the PUT must keep valueType JSON, got %+v", puts)
						}
						return nil
					}),
			},
		},
	})

	// Control: a fixture schema with Default: STRING plans a type change JSON -> STRING for the same
	// import, and the PUT carries it.
	nf := newFake(t)
	np := nf.addProject("app")
	nf.put(np, "development", "J", `{"a":1}`).ValueType = "JSON"
	naiveBody := naiveHCL(np.ID, "development", "J", `{"a":1}`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: naiveFactories(testClient(t, nf)),
		Steps: []resource.TestStep{
			{ResourceName: "naive_secret.s", Config: naiveBody, ImportState: true, ImportStatePersist: true, ImportStateId: np.ID + ":development:J"},
			{
				Config: naiveBody,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("naive_secret.s", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("naive_secret.s", tfjsonpath.New("value_type"), knownvalue.StringExact("STRING")),
				}},
			},
		},
	})
	puts := nf.requestsMatching("PUT", "/secrets/J")
	if len(puts) != 1 || !strings.Contains(puts[0].Body, `"valueType":"STRING"`) {
		t.Fatalf("control failed: the defaulted schema should have sent STRING, got %+v", puts)
	}
}

// Out-of-band drift end to end: the next plan shows an update on value and apply re-sends it.
func TestUnitDriftPlansUpdate(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	body := cfg(f, "0s", secretHCL(p.ID, "development", "K", "  value = \"mine\""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: body},
			{PreConfig: func() { f.put(p, "development", "K", "someone else") }, Config: body, PlanOnly: true, ExpectNonEmptyPlan: true},
			{
				Config: body,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ohapi_secret.s", plancheck.ResourceActionUpdate),
				}},
				Check: resource.TestCheckResourceAttr("ohapi_secret.s", "version", "3"),
			},
		},
	})
	if f.valueHits != 0 {
		t.Fatal("drift detection must never read /value")
	}
}

// Data sources.
func TestUnitDataSources(t *testing.T) {
	f := newFake(t)
	p := f.addProject("lookup")
	f.put(p, "development", "A", "alpha")
	f.put(p, "development", "REF", "${A}-x")
	hcl := fmt.Sprintf(`
data "ohapi_organizations" "all" {}
data "ohapi_organization" "by_slug" { slug = "fake" }
data "ohapi_project" "p" {
  organization_id = data.ohapi_organization.by_slug.id
  slug            = "lookup"
}
data "ohapi_secret_value" "a" {
  project_id  = data.ohapi_project.p.id
  environment = "development"
  key         = "A"
}
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps: []resource.TestStep{
			{Config: cfg(f, "0s", `data "ohapi_project" "bad" { slug = "lookup" }`), ExpectError: regexp.MustCompile(`organization_id`)},
			{
				Config: cfg(f, "0s", hcl),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("data.ohapi_organizations.all", "organizations.#", "1"),
					resource.TestCheckResourceAttr("data.ohapi_organization.by_slug", "require_dual_control_on_production", "false"),
					resource.TestCheckResourceAttr("data.ohapi_project.p", "id", p.ID),
					resource.TestCheckResourceAttr("data.ohapi_project.p", "environments.#", "3"),
					resource.TestCheckResourceAttr("data.ohapi_secret_value.a", "value", "alpha"),
				),
			}},
	})
}

// Plan-time validation mirrors the server's schemas.
func TestUnitSchemaValidation(t *testing.T) {
	f := newFake(t)
	p := f.addProject("app")
	for name, tc := range map[string]struct{ extra, want string }{
		"both value and value_wo": {"  value = \"a\"\n  value_wo = \"b\"\n  value_wo_version = 1", `(?i)(only one|exactly one|cannot be configured)`},
		"neither":                 {"", `(?i)(exactly one|no attribute specified|must be specified)`},
		"bad type":                {"  value = \"a\"\n  value_type = \"NOPE\"", `value_type`},
		"wo version alone":        {"  value = \"a\"\n  value_wo_version = 1", `value_wo`},
		"wo without version":      {"  value_wo = \"a\"", `value_wo_version`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testFactories,
				Steps:                    []resource.TestStep{{Config: cfg(f, "0s", secretHCL(p.ID, "development", "K", tc.extra)), PlanOnly: true, ExpectError: regexp.MustCompile(tc.want)}},
			})
		})
	}
	bad := cfg(f, "0s", secretHCL(p.ID, "Dev", "bad-key", "  value = \"a\""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testFactories,
		Steps:                    []resource.TestStep{{Config: bad, PlanOnly: true, ExpectError: regexp.MustCompile(`(?s)environment|key`)}},
	})
	if len(f.requests) != 0 {
		t.Fatal("plan-time validation must make no request")
	}
}
