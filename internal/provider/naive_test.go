package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

// The controls in unit_test.go need the rejected designs to run through Terraform, not beside it.
// naiveProvider is a fixture provider with one resource, naive_secret, that makes each rejected
// choice: Create saves the plan on a 202, Update returns the prior state on a 202 and leaves no
// marker, and value_type has a schema Default of STRING. It exists only in tests.

type naiveProvider struct{ c *client.Client }

func naiveFactories(c *client.Client) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"naive": providerserver.NewProtocol6WithError(&naiveProvider{c: c}),
	}
}

func (p *naiveProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "naive"
}
func (p *naiveProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}
func (p *naiveProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData = p.c
}
func (p *naiveProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{func() resource.Resource { return &naiveSecret{} }}
}
func (p *naiveProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

type naiveSecret struct{ c *client.Client }

type naiveModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Environment types.String `tfsdk:"environment"`
	Key         types.String `tfsdk:"key"`
	Value       types.String `tfsdk:"value"`
	ValueType   types.String `tfsdk:"value_type"`
}

func (r *naiveSecret) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *naiveSecret) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = rschema.Schema{Attributes: map[string]rschema.Attribute{
		"id":          rschema.StringAttribute{Computed: true},
		"project_id":  rschema.StringAttribute{Required: true},
		"environment": rschema.StringAttribute{Required: true},
		"key":         rschema.StringAttribute{Required: true},
		"value":       rschema.StringAttribute{Optional: true},
		// The rejected design: a schema default that plans a type change on import.
		"value_type": rschema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("STRING")},
	}}
}

func (r *naiveSecret) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if c, ok := req.ProviderData.(*client.Client); ok {
		r.c = c
	}
}

func (r *naiveSecret) write(ctx context.Context, m naiveModel) error {
	_, err := r.c.PutSecret(ctx, m.ProjectID.ValueString(), m.Environment.ValueString(), m.Key.ValueString(),
		client.SecretWrite{Value: m.Value.ValueString(), ValueType: m.ValueType.ValueString()}, true)
	return err
}

// Create saves the plan whatever the answer, including a 202.
func (r *naiveSecret) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan naiveModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.c.CreateSecret(ctx, plan.ProjectID.ValueString(), plan.Environment.ValueString(), plan.Key.ValueString(),
		client.SecretWrite{Value: plan.Value.ValueString(), ValueType: plan.ValueType.ValueString()}, true)
	var pending *client.Pending
	if err != nil && !asPending(err, &pending) {
		resp.Diagnostics.AddError("create failed", err.Error())
		return
	}
	plan.ID = types.StringValue(plan.ProjectID.ValueString() + ":" + plan.Environment.ValueString() + ":" + plan.Key.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read keeps the state, except that it takes value_type from the server (what an import needs).
func (r *naiveSecret) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st naiveModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if meta, err := r.c.GetSecret(ctx, st.ProjectID.ValueString(), st.Environment.ValueString(), st.Key.ValueString()); err == nil {
		st.ValueType = types.StringValue(meta.ValueType)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

// Update returns the prior state on a 202: no state change, no marker.
func (r *naiveSecret) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior naiveModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = prior.ID
	if err := r.write(ctx, plan); err != nil {
		var pending *client.Pending
		if asPending(err, &pending) {
			resp.Diagnostics.AddError("queued", "change request "+pending.ChangeRequestID)
			return // resp.State is still the prior state
		}
		resp.Diagnostics.AddError("update failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *naiveSecret) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

func (r *naiveSecret) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("key"), parts[2])...)
}

// loggingTransport is the rejected client: it debug-logs every response body.
type loggingTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

func (l loggingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := l.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	raw, _ := readAllAndRestore(resp)
	tflog.Debug(l.ctx, "response", map[string]any{"body": string(raw)})
	return resp, nil
}

func readAllAndRestore(resp *http.Response) ([]byte, error) {
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, err
}

func asPending(err error, target **client.Pending) bool { return errors.As(err, target) }
