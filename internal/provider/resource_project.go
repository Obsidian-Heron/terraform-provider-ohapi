package provider

import (
	"context"
	"errors"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

var (
	_ resource.Resource                = &projectResource{}
	_ resource.ResourceWithConfigure   = &projectResource{}
	_ resource.ResourceWithImportState = &projectResource{}

	// src/lib/workspace-schemas.ts
	slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	// src/lib/api/paths.ts
	environmentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	secretKeyPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func NewProjectResource() resource.Resource { return &projectResource{} }

type projectResource struct{ pd *providerData }

type projectModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Name           types.String `tfsdk:"name"`
	Slug           types.String `tfsdk:"slug"`
	CreatedAt      types.String `tfsdk:"created_at"`
}

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An ohapi project. Deleting it deletes every environment and secret in it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Description: "The project id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"organization_id": schema.StringAttribute{
				Required: true, Description: "The organization id. Changing it replaces the project.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Required: true, Description: "The display name.",
				Validators: []validator.String{stringvalidator.LengthBetween(1, 100)},
			},
			"slug": schema.StringAttribute{
				Required: true,
				Description: "The project slug: lowercase letters, numbers and dashes. A slug change is a delete-and-recreate in AWS Secrets Manager " +
					"for every environment, on that environment's next secret write.",
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 64),
					stringvalidator.RegexMatches(slugPattern, "must use lowercase letters, numbers and dashes, for example acme-corp"),
				},
			},
			"created_at": schema.StringAttribute{
				Computed: true, Description: "When the project was created.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.pd = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.pd.Client.CreateProject(ctx, plan.OrganizationID.ValueString(), plan.Name.ValueString(), plan.Slug.ValueString())
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status == 409 {
			resp.Diagnostics.AddError("Project already exists",
				"A project with slug "+plan.Slug.ValueString()+" already exists in that organization. Import it: "+
					"`terraform import ohapi_project.<name> <id>`, where <id> is data.ohapi_project's id for that slug.")
			return
		}
		addAPIError(&resp.Diagnostics, "Could not create the project", err)
		return
	}
	project, err := r.pd.Client.GetProject(ctx, created.ID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the new project", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, projectFrom(project))...)
}

func projectFrom(p *client.Project) *projectModel {
	return &projectModel{
		ID:             types.StringValue(p.ID),
		OrganizationID: types.StringValue(p.OrganizationID),
		Name:           types.StringValue(p.Name),
		Slug:           types.StringValue(p.Slug),
		CreatedAt:      types.StringValue(p.CreatedAt),
	}
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, err := r.pd.Client.GetProject(ctx, state.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the project", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, projectFrom(project))...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.pd.Client.UpdateProject(ctx, state.ID.ValueString(), plan.Name.ValueString(), plan.Slug.ValueString()); err != nil {
		addAPIError(&resp.Diagnostics, "Could not update the project", err)
		return
	}
	project, err := r.pd.Client.GetProject(ctx, state.ID.ValueString())
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the updated project", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, projectFrom(project))...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// x-confirm-destroy is the slug from state. The plan's destroy line is the only prompt.
	err := r.pd.Client.DeleteProject(ctx, state.ID.ValueString(), state.Slug.ValueString())
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		addAPIError(&resp.Diagnostics, "Could not delete the project", err)
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
