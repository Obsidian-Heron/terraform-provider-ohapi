package provider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

var (
	_ datasource.DataSourceWithConfigure = &organizationsDataSource{}
	_ datasource.DataSourceWithConfigure = &organizationDataSource{}
	_ datasource.DataSourceWithConfigure = &projectDataSource{}
	_ datasource.DataSourceWithConfigure = &secretValueDataSource{}
)

// orgModel is one organization, in both the list and the single data source.
type orgModel struct {
	ID                             types.String `tfsdk:"id"`
	Name                           types.String `tfsdk:"name"`
	Slug                           types.String `tfsdk:"slug"`
	Role                           types.String `tfsdk:"role"`
	RequireDualControlOnProduction types.Bool   `tfsdk:"require_dual_control_on_production"`
	ProductionApprovalQuorum       types.Int64  `tfsdk:"production_approval_quorum"`
}

func orgFrom(o client.Organization) orgModel {
	return orgModel{
		ID: types.StringValue(o.ID), Name: types.StringValue(o.Name), Slug: types.StringValue(o.Slug), Role: types.StringValue(o.Role),
		RequireDualControlOnProduction: types.BoolValue(o.RequireDualControlOnProduction),
		ProductionApprovalQuorum:       types.Int64Value(o.ProductionApprovalQuorum),
	}
}

var orgAttributes = map[string]schema.Attribute{
	"name": schema.StringAttribute{Computed: true},
	"role": schema.StringAttribute{Computed: true, Description: "The role of the API key's owner in this organization."},
	"require_dual_control_on_production": schema.BoolAttribute{
		Computed: true, Description: "When true, a write to production is queued for a second admin.",
	},
	"production_approval_quorum": schema.Int64Attribute{Computed: true},
}

func configureDS(raw any, diags interface{ AddError(string, string) }) *providerData {
	if raw == nil {
		return nil
	}
	data, ok := raw.(*providerData)
	if !ok {
		diags.AddError("Unexpected provider data", "The provider data has an unexpected type.")
		return nil
	}
	return data
}

// --- ohapi_organizations ---------------------------------------------------------------------

func NewOrganizationsDataSource() datasource.DataSource { return &organizationsDataSource{} }

type organizationsDataSource struct{ pd *providerData }

type organizationsModel struct {
	ID            types.String `tfsdk:"id"`
	Organizations []orgModel   `tfsdk:"organizations"`
}

func (d *organizationsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organizations"
}

func (d *organizationsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	nested := map[string]schema.Attribute{
		"id":   schema.StringAttribute{Computed: true},
		"slug": schema.StringAttribute{Computed: true},
	}
	for k, v := range orgAttributes {
		nested[k] = v
	}
	resp.Schema = schema.Schema{
		Description: "Every organization the API key's owner belongs to.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true},
			"organizations": schema.ListNestedAttribute{
				Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: nested},
			},
		},
	}
}

func (d *organizationsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.pd = configureDS(req.ProviderData, &resp.Diagnostics)
}

func (d *organizationsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	orgs, err := d.pd.Client.ListOrganizations(ctx)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not list organizations", err)
		return
	}
	out := organizationsModel{ID: types.StringValue("organizations"), Organizations: make([]orgModel, 0, len(orgs))}
	for _, o := range orgs {
		out.Organizations = append(out.Organizations, orgFrom(o))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// --- ohapi_organization ----------------------------------------------------------------------

func NewOrganizationDataSource() datasource.DataSource { return &organizationDataSource{} }

type organizationDataSource struct{ pd *providerData }

func (d *organizationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization"
}

func (d *organizationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Optional: true, Computed: true, Description: "The organization id.",
			Validators: []validator.String{stringvalidator.ExactlyOneOf(path.MatchRoot("slug"))},
		},
		"slug": schema.StringAttribute{Optional: true, Computed: true, Description: "The organization slug."},
	}
	for k, v := range orgAttributes {
		attrs[k] = v
	}
	resp.Schema = schema.Schema{Description: "One organization, by id or slug.", Attributes: attrs}
}

func (d *organizationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.pd = configureDS(req.ProviderData, &resp.Diagnostics)
}

func (d *organizationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg orgModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var found *client.Organization
	if !cfg.ID.IsNull() {
		o, err := d.pd.Client.GetOrganization(ctx, cfg.ID.ValueString())
		if err != nil && !errors.Is(err, client.ErrNotFound) {
			addAPIError(&resp.Diagnostics, "Could not read the organization", err)
			return
		}
		found = o
	} else {
		orgs, err := d.pd.Client.ListOrganizations(ctx)
		if err != nil {
			addAPIError(&resp.Diagnostics, "Could not list organizations", err)
			return
		}
		for i := range orgs {
			if orgs[i].Slug == cfg.Slug.ValueString() {
				found = &orgs[i]
				break
			}
		}
	}
	if found == nil {
		resp.Diagnostics.AddError("Organization not found", "No organization with that id or slug, or this key cannot reach it.")
		return
	}
	out := orgFrom(*found)
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// --- ohapi_project ---------------------------------------------------------------------------

func NewProjectDataSource() datasource.DataSource { return &projectDataSource{} }

type projectDataSource struct{ pd *providerData }

type envRefModel struct {
	ID   types.String `tfsdk:"id"`
	Name types.String `tfsdk:"name"`
}

type projectDSModel struct {
	ID             types.String  `tfsdk:"id"`
	OrganizationID types.String  `tfsdk:"organization_id"`
	Slug           types.String  `tfsdk:"slug"`
	Name           types.String  `tfsdk:"name"`
	Role           types.String  `tfsdk:"role"`
	Environments   []envRefModel `tfsdk:"environments"`
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "One project, by id or by organization_id and slug. A slug alone is refused: slugs are unique per organization, not globally.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional: true, Computed: true, Description: "The project id.",
				Validators: []validator.String{stringvalidator.ExactlyOneOf(path.MatchRoot("slug"))},
			},
			"slug": schema.StringAttribute{
				Optional: true, Computed: true, Description: "The project slug. Requires organization_id.",
				Validators: []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("organization_id"))},
			},
			"organization_id": schema.StringAttribute{Optional: true, Computed: true},
			"name":            schema.StringAttribute{Computed: true},
			"role":            schema.StringAttribute{Computed: true},
			"environments": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id": schema.StringAttribute{Computed: true}, "name": schema.StringAttribute{Computed: true},
				}},
			},
		},
	}
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.pd = configureDS(req.ProviderData, &resp.Diagnostics)
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg projectDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var (
		p   *client.Project
		err error
	)
	if !cfg.ID.IsNull() {
		p, err = d.pd.Client.GetProject(ctx, cfg.ID.ValueString())
	} else {
		p, err = d.pd.Client.FindProject(ctx, cfg.OrganizationID.ValueString(), cfg.Slug.ValueString())
	}
	if errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Project not found", "No such project, or this key cannot reach it.")
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the project", err)
		return
	}
	out := projectDSModel{
		ID: types.StringValue(p.ID), OrganizationID: types.StringValue(p.OrganizationID), Slug: types.StringValue(p.Slug),
		Name: types.StringValue(p.Name), Role: types.StringValue(p.Role), Environments: make([]envRefModel, 0, len(p.Environments)),
	}
	for _, e := range p.Environments {
		out.Environments = append(out.Environments, envRefModel{ID: types.StringValue(e.ID), Name: types.StringValue(e.Name)})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// --- ohapi_secret_value ----------------------------------------------------------------------

func NewSecretValueDataSource() datasource.DataSource { return &secretValueDataSource{} }

type secretValueDataSource struct{ pd *providerData }

type secretValueModel struct {
	ProjectID   types.String `tfsdk:"project_id"`
	Environment types.String `tfsdk:"environment"`
	Key         types.String `tfsdk:"key"`
	Value       types.String `tfsdk:"value"`
	IsReference types.Bool   `tfsdk:"is_reference"`
	Resolved    types.Bool   `tfsdk:"resolved"`
	ValueType   types.String `tfsdk:"value_type"`
	ExpiresAt   types.String `tfsdk:"expires_at"`
}

func (d *secretValueDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret_value"
}

func (d *secretValueDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a secret's value. **Every plan and every refresh that reads this data source writes one READ audit row naming the key. " +
			"The value is stored in the state file and in every saved plan file: Sensitive hides it from the console, not from the backend.** " +
			"An expired secret is an error.",
		Attributes: map[string]schema.Attribute{
			"project_id":   schema.StringAttribute{Required: true},
			"environment":  schema.StringAttribute{Required: true},
			"key":          schema.StringAttribute{Required: true},
			"value":        schema.StringAttribute{Computed: true, Sensitive: true, Description: "The secret value. It is stored in state."},
			"is_reference": schema.BoolAttribute{Computed: true},
			"resolved":     schema.BoolAttribute{Computed: true, Description: "True when ${OTHER_KEY} placeholders were replaced."},
			"value_type":   schema.StringAttribute{Computed: true},
			"expires_at":   schema.StringAttribute{Computed: true},
		},
	}
}

func (d *secretValueDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.pd = configureDS(req.ProviderData, &resp.Diagnostics)
}

func (d *secretValueDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg secretValueModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	v, err := d.pd.Client.GetSecretValue(ctx, cfg.ProjectID.ValueString(), cfg.Environment.ValueString(), cfg.Key.ValueString())
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the secret value", err)
		return
	}
	cfg.Value = types.StringValue(v.Value)
	cfg.IsReference = types.BoolValue(v.IsReference)
	cfg.Resolved = types.BoolValue(v.Resolved)
	cfg.ValueType = types.StringValue(v.ValueType)
	cfg.ExpiresAt = stringValue(v.ExpiresAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
