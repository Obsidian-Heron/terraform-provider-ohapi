package provider

import (
	"context"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

var (
	_ resource.Resource                = &environmentResource{}
	_ resource.ResourceWithConfigure   = &environmentResource{}
	_ resource.ResourceWithImportState = &environmentResource{}
)

func NewEnvironmentResource() resource.Resource { return &environmentResource{} }

type environmentResource struct{ pd *providerData }

type environmentModel struct {
	ID            types.String `tfsdk:"id"`
	ProjectID     types.String `tfsdk:"project_id"`
	Name          types.String `tfsdk:"name"`
	EnvironmentID types.String `tfsdk:"environment_id"`
}

func (r *environmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_environment"
}

func (r *environmentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An ohapi environment. Every change replaces it, and a replace destroys every secret in it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Description: "<project_id>:<name>.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Required: true, Description: "The project id. Changing it replaces the environment.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "The environment name. A rename is a silent outage for every caller, so a change replaces the environment " +
					"(a destroy plus a create: the destroy deletes every secret in it).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 64),
					stringvalidator.RegexMatches(environmentNamePattern, "must use lowercase letters, numbers, dashes and underscores"),
				},
			},
			"environment_id": schema.StringAttribute{
				Computed: true, Description: "The environment id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *environmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.pd = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *environmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan environmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, name := plan.ProjectID.ValueString(), plan.Name.ValueString()
	env, err := r.pd.Client.CreateEnvironment(ctx, project, name)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status == 409 {
			resp.Diagnostics.AddError("Environment already exists",
				"An environment named "+name+" already exists in that project. Import it: `terraform import ohapi_environment.<name> "+project+":"+name+"`. "+
					"The development, preview and production environments are created with every project.")
			return
		}
		addAPIError(&resp.Diagnostics, "Could not create the environment", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &environmentModel{
		ID: types.StringValue(project + ":" + name), ProjectID: plan.ProjectID, Name: plan.Name, EnvironmentID: types.StringValue(env.ID),
	})...)
}

func (r *environmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state environmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	env, err := r.pd.Client.GetEnvironment(ctx, state.ProjectID.ValueString(), state.Name.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the environment", err)
		return
	}
	state.EnvironmentID = types.StringValue(env.ID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is unreachable: every input replaces the resource.
func (r *environmentResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Environments cannot be updated", "Every environment argument replaces the resource. This is a provider bug.")
}

func (r *environmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state environmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// x-confirm-destroy is the name from state. It cannot override dual control on production.
	err := r.pd.Client.DeleteEnvironment(ctx, state.ProjectID.ValueString(), state.Name.ValueString())
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		addAPIError(&resp.Diagnostics, "Could not delete the environment", err)
	}
}

func (r *environmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError("Invalid import id", "Use <project_id>:<environment name>.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &environmentModel{
		ID: types.StringValue(req.ID), ProjectID: types.StringValue(parts[0]), Name: types.StringValue(parts[1]), EnvironmentID: types.StringNull(),
	})...)
}
