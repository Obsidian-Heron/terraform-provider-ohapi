package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-timetypes/timetypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

var (
	_ resource.Resource                = &secretResource{}
	_ resource.ResourceWithConfigure   = &secretResource{}
	_ resource.ResourceWithImportState = &secretResource{}
)

const (
	privateChangeRequestKey = "pending_change_request_id"
	privateBaseVersionKey   = "base_version"
)

func NewSecretResource() resource.Resource { return &secretResource{} }

type secretResource struct{ pd *providerData }

type secretModel struct {
	ID                types.String      `tfsdk:"id"`
	ProjectID         types.String      `tfsdk:"project_id"`
	Environment       types.String      `tfsdk:"environment"`
	Key               types.String      `tfsdk:"key"`
	Value             types.String      `tfsdk:"value"`
	ValueWO           types.String      `tfsdk:"value_wo"`
	ValueWOVersion    types.Int64       `tfsdk:"value_wo_version"`
	ValueType         types.String      `tfsdk:"value_type"`
	FormatRegex       types.String      `tfsdk:"format_regex"`
	RotationDueAt     timetypes.RFC3339 `tfsdk:"rotation_due_at"`
	ExpiresAt         timetypes.RFC3339 `tfsdk:"expires_at"`
	Note              types.String      `tfsdk:"note"`
	ConfirmProduction types.Bool        `tfsdk:"confirm_production"`
	SecretID          types.String      `tfsdk:"secret_id"`
	Version           types.Int64       `tfsdk:"version"`
	IsReference       types.Bool        `tfsdk:"is_reference"`
	UpdatedAt         types.String      `tfsdk:"updated_at"`
}

func (r *secretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *secretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A secret in an ohapi environment. Read never fetches the value: it reads metadata, and `version` is the drift signal.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Description: "<project_id>:<environment>:<KEY>.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{Required: true, Description: "The project id.", PlanModifiers: replace},
			"environment": schema.StringAttribute{
				Required: true, Description: "The environment name.", PlanModifiers: replace,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 64),
					stringvalidator.RegexMatches(environmentNamePattern, "must use lowercase letters, numbers, dashes and underscores"),
				},
			},
			"key": schema.StringAttribute{
				Required: true, Description: "The secret key. It must look like an environment variable name.", PlanModifiers: replace,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 255),
					stringvalidator.RegexMatches(secretKeyPattern, "must look like an environment variable name, for example DATABASE_URL"),
				},
			},
			"value": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "The secret value. **It is stored in the Terraform state file.** Use value_wo to keep it out of state. Exactly one of value and value_wo is required.",
				Validators: []validator.String{
					stringvalidator.LengthAtMost(64 * 1024),
					stringvalidator.ExactlyOneOf(path.MatchRoot("value_wo")),
				},
			},
			"value_wo": schema.StringAttribute{
				Optional: true, Sensitive: true, WriteOnly: true,
				Description: "A write-only secret value. It is never stored in the plan or the state. Needs Terraform 1.11 or later. Bump value_wo_version to send it again.",
				// Without the version, a drifted value could never show in the plan: nullWrite has no attribute to null.
				Validators: []validator.String{stringvalidator.LengthAtMost(64 * 1024), stringvalidator.AlsoRequires(path.MatchRoot("value_wo_version"))},
			},
			"value_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Change this number to send value_wo again.",
				Validators:  []validator.Int64{int64validator.AlsoRequires(path.MatchRoot("value_wo"))},
			},
			"value_type": schema.StringAttribute{
				Optional: true, Computed: true,
				Description:   "STRING (the default on create), JSON, PASSWORD or CERTIFICATE. The server checks the value against the type.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Validators:    []validator.String{stringvalidator.OneOf("STRING", "JSON", "PASSWORD", "CERTIFICATE")},
			},
			"format_regex": schema.StringAttribute{
				Optional:    true,
				Description: "A regular expression the value must match. Unset clears one that was set in the dashboard.",
				Validators:  []validator.String{stringvalidator.LengthAtMost(200)},
			},
			"rotation_due_at": schema.StringAttribute{
				CustomType: timetypes.RFC3339Type{}, Optional: true,
				Description: "When the secret is due for rotation (RFC 3339). Unset clears it.",
			},
			"expires_at": schema.StringAttribute{
				CustomType: timetypes.RFC3339Type{}, Optional: true,
				Description: "When the secret expires (RFC 3339). Unset clears it.",
			},
			"note": schema.StringAttribute{
				Optional: true, Description: "A note sent with every write. It is never read back.",
				Validators: []validator.String{stringvalidator.LengthAtMost(500)},
			},
			"confirm_production": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Set to true to send x-confirm-production on writes. A write to an environment named production is refused without it.",
			},
			"secret_id": schema.StringAttribute{
				Computed: true, Description: "The secret id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"version":      schema.Int64Attribute{Computed: true, Description: "The highest version. Every value write adds one; a direct metadata write adds none; an approved dual-control metadata change adds one."},
			"is_reference": schema.BoolAttribute{Computed: true, Description: "True when the value holds ${OTHER_KEY} placeholders."},
			"updated_at":   schema.StringAttribute{Computed: true, Description: "When the secret last changed."},
		},
	}
}

func (r *secretResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.pd = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

// --- state helpers ---------------------------------------------------------------------------

func secretID(project, env, key string) types.String {
	return types.StringValue(project + ":" + env + ":" + key)
}

// applyComputed copies the metadata-derived computed attributes.
func applyComputed(m *secretModel, meta *client.SecretMeta) {
	m.SecretID = types.StringValue(meta.ID)
	m.Version = types.Int64Value(meta.Version)
	m.IsReference = types.BoolValue(meta.IsReference)
	m.UpdatedAt = types.StringValue(meta.UpdatedAt)
	m.ValueType = types.StringValue(meta.ValueType)
}

// applyMeta copies everything the server holds. The framework's semantic equality for the RFC 3339
// type keeps the prior spelling of a timestamp the server echoes with ".000Z".
func applyMeta(m *secretModel, meta *client.SecretMeta) {
	applyComputed(m, meta)
	m.FormatRegex = stringValue(meta.FormatRegex)
	m.RotationDueAt = timeValue(meta.RotationDueAt)
	m.ExpiresAt = timeValue(meta.ExpiresAt)
}

func timeValue(p *string) timetypes.RFC3339 {
	if p == nil {
		return timetypes.NewRFC3339Null()
	}
	return timetypes.NewRFC3339ValueMust(*p)
}

func timePtr(v timetypes.RFC3339) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	return &s
}

// copyComputed takes the computed attributes from the prior state: the remote has not changed.
func copyComputed(dst, from *secretModel) {
	dst.SecretID, dst.Version, dst.IsReference, dst.UpdatedAt = from.SecretID, from.Version, from.IsReference, from.UpdatedAt
	if dst.ValueType.IsUnknown() || dst.ValueType.IsNull() {
		dst.ValueType = from.ValueType
	}
}

func timesEqual(ctx context.Context, a, b timetypes.RFC3339) bool {
	if a.IsNull() || b.IsNull() {
		return a.IsNull() == b.IsNull()
	}
	eq, _ := a.StringSemanticEquals(ctx, b)
	return eq
}

// nullWrite drops the stored write so the next plan shows an update on it and apply re-sends the
// configured value. Which attribute depends on which one this resource uses.
func nullWrite(m *secretModel) {
	switch {
	case !m.Value.IsNull():
		m.Value = types.StringNull()
	case !m.ValueWOVersion.IsNull():
		m.ValueWOVersion = types.Int64Null()
	}
}

// --- Read: the drift rule --------------------------------------------------------------------

// pendingMarker is private state written by an Update that answered 202.
type pendingMarker struct {
	ChangeRequestID string
	BaseVersion     int64
}

type readResult struct {
	State    secretModel
	Remove   bool
	Marker   *pendingMarker // nil clears the marker
	Warnings []string
}

// reconcileSecret is the whole of Read. It never calls /value.
func reconcileSecret(ctx context.Context, c *client.Client, prior secretModel, marker *pendingMarker) (readResult, error) {
	meta, err := c.GetSecret(ctx, prior.ProjectID.ValueString(), prior.Environment.ValueString(), prior.Key.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		// The secret is gone; a pending marker does not change that.
		return readResult{Remove: true}, nil
	}
	if err != nil {
		return readResult{}, err
	}
	next := prior

	if marker != nil {
		cr, err := c.GetChangeRequest(ctx, marker.ChangeRequestID)
		if err != nil {
			return readResult{}, err
		}
		switch cr.Status {
		case "PENDING":
			// Nothing of ours has landed, so every bump seen so far is somebody else's.
			return readResult{
				State:  prior,
				Marker: &pendingMarker{ChangeRequestID: marker.ChangeRequestID, BaseVersion: meta.Version},
				Warnings: []string{"change request " + marker.ChangeRequestID + " is awaiting approval; the value in state is not live until it is applied. " +
					"Do not apply again before then: a re-apply files a new request and, if you are an admin, cancels this one."},
			}, nil
		case "APPLIED":
			applyMeta(&next, meta)
			// One bump observed and exactly one accounted for: the stored bytes are ours.
			// APPLIED alone proves nothing about which bytes are stored.
			if meta.Version != marker.BaseVersion+1 {
				nullWrite(&next)
			}
			return readResult{State: next}, nil
		case "REJECTED", "CANCELLED":
			applyMeta(&next, meta)
			nullWrite(&next)
			return readResult{State: next, Warnings: []string{
				"change request " + marker.ChangeRequestID + " was " + strings.ToLower(cr.Status) + noteSuffix(cr.Note) +
					". Nothing of ours landed; the next apply files a new request.",
			}}, nil
		default:
			return readResult{}, errors.New("change request " + marker.ChangeRequestID + " has an unexpected status " + cr.Status)
		}
	}

	if !prior.Version.IsNull() && prior.Version.ValueInt64() != meta.Version {
		nullWrite(&next)
	}
	applyMeta(&next, meta)
	return readResult{State: next}, nil
}

func loadMarker(ctx context.Context, private privateState, diags *diag.Diagnostics) *pendingMarker {
	rawID, d := private.GetKey(ctx, privateChangeRequestKey)
	diags.Append(d...)
	if len(rawID) == 0 {
		return nil
	}
	rawBase, d := private.GetKey(ctx, privateBaseVersionKey)
	diags.Append(d...)
	var m pendingMarker
	if json.Unmarshal(rawID, &m.ChangeRequestID) != nil || json.Unmarshal(rawBase, &m.BaseVersion) != nil {
		diags.AddError("Corrupt private state", "The pending change request marker could not be read.")
		return nil
	}
	return &m
}

func storeMarker(ctx context.Context, private privateState, m *pendingMarker, diags *diag.Diagnostics) {
	if m == nil {
		diags.Append(private.SetKey(ctx, privateChangeRequestKey, nil)...)
		diags.Append(private.SetKey(ctx, privateBaseVersionKey, nil)...)
		return
	}
	id, _ := json.Marshal(m.ChangeRequestID)
	base, _ := json.Marshal(m.BaseVersion)
	diags.Append(private.SetKey(ctx, privateChangeRequestKey, id)...)
	diags.Append(private.SetKey(ctx, privateBaseVersionKey, base)...)
}

// privateState is the part of the framework's private state this file uses.
type privateState interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

func (r *secretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	marker := loadMarker(ctx, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := reconcileSecret(ctx, r.pd.Client, prior, marker)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the secret", err)
		return
	}
	if res.Remove {
		resp.State.RemoveResource(ctx)
		return
	}
	for _, w := range res.Warnings {
		resp.Diagnostics.AddWarning("Change request pending or resolved", w)
	}
	storeMarker(ctx, resp.Private, res.Marker, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &res.State)...)
}

// --- writes ----------------------------------------------------------------------------------

func valueFrom(ctx context.Context, plan secretModel, config interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}, diags *diag.Diagnostics) string {
	if !plan.Value.IsNull() {
		return plan.Value.ValueString()
	}
	var wo types.String
	diags.Append(config.GetAttribute(ctx, path.Root("value_wo"), &wo)...)
	return wo.ValueString()
}

func writeBody(plan secretModel, value string) client.SecretWrite {
	valueType := "STRING"
	if !plan.ValueType.IsNull() && !plan.ValueType.IsUnknown() {
		valueType = plan.ValueType.ValueString()
	}
	return client.SecretWrite{
		Value:         value,
		ValueType:     valueType,
		FormatRegex:   stringPtr(plan.FormatRegex),
		RotationDueAt: timePtr(plan.RotationDueAt),
		ExpiresAt:     timePtr(plan.ExpiresAt),
		Note:          stringPtr(plan.Note),
	}
}

func (r *secretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	value := valueFrom(ctx, plan, req.Config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	project, env, key := plan.ProjectID.ValueString(), plan.Environment.ValueString(), plan.Key.ValueString()
	confirm := plan.ConfirmProduction.ValueBool()

	_, err := r.pd.Client.CreateSecret(ctx, project, env, key, writeBody(plan, value), confirm)
	if err != nil {
		var pending *client.Pending
		var apiErr *client.APIError
		switch {
		case errors.As(err, &pending):
			perr := handlePending(ctx, r.pd.Client, pending, r.pd.ChangeRequestTimeout)
			var na *notApplied
			if errors.As(perr, &na) {
				// State stays null: a Create that errors with state is saved tainted, and the
				// next plan would destroy and re-create it.
				resp.Diagnostics.AddError("Change request queued", createQueuedMessage(na.ID))
				return
			}
			if perr != nil {
				addAPIError(&resp.Diagnostics, "Change request did not apply", perr)
				return
			}
		case errors.As(err, &apiErr) && apiErr.Status == 409:
			resp.Diagnostics.AddError("Secret already exists",
				"A secret with key "+key+" already exists in that environment. Import it: `terraform import ohapi_secret.<name> "+project+":"+env+":"+key+"`.")
			return
		default:
			addAPIError(&resp.Diagnostics, "Could not create the secret", err)
			return
		}
	}

	meta, err := r.pd.Client.GetSecret(ctx, project, env, key)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the new secret", err)
		return
	}
	plan.ID = secretID(project, env, key)
	applyComputed(&plan, meta)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *secretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, env, key := state.ProjectID.ValueString(), state.Environment.ValueString(), state.Key.ValueString()
	confirm := plan.ConfirmProduction.ValueBool()

	valueChanged := !plan.Value.Equal(state.Value) || !plan.ValueWOVersion.Equal(state.ValueWOVersion) || !plan.ValueType.Equal(state.ValueType)
	metaChanged := !plan.FormatRegex.Equal(state.FormatRegex) ||
		!timesEqual(ctx, plan.RotationDueAt, state.RotationDueAt) || !timesEqual(ctx, plan.ExpiresAt, state.ExpiresAt)

	var err error
	switch {
	case valueChanged:
		value := valueFrom(ctx, plan, req.Config, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		_, err = r.pd.Client.PutSecret(ctx, project, env, key, writeBody(plan, value), confirm)
	case metaChanged:
		err = r.pd.Client.PatchSecret(ctx, project, env, key, client.SecretPatch{
			FormatRegex: stringPtr(plan.FormatRegex), RotationDueAt: timePtr(plan.RotationDueAt),
			ExpiresAt: timePtr(plan.ExpiresAt), Note: stringPtr(plan.Note),
		}, confirm)
	default:
		// Only note or confirm_production changed. A PATCH with none of the three is a 422.
		next := plan
		copyComputed(&next, &state)
		resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
		return
	}

	if err != nil {
		var pending *client.Pending
		if !errors.As(err, &pending) {
			addAPIError(&resp.Diagnostics, "Could not update the secret", err)
			return
		}
		perr := handlePending(ctx, r.pd.Client, pending, r.pd.ChangeRequestTimeout)
		var na *notApplied
		if errors.As(perr, &na) {
			// State becomes the plan with the computed attributes from the prior state, plus a marker
			// saying the configured bytes are not live. Read converges from it.
			next := plan
			copyComputed(&next, &state)
			resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
			storeMarker(ctx, resp.Private, &pendingMarker{ChangeRequestID: na.ID, BaseVersion: state.Version.ValueInt64()}, &resp.Diagnostics)
			resp.Diagnostics.AddError("Change request queued", updateQueuedMessage(na.ID))
			return
		}
		if perr != nil {
			addAPIError(&resp.Diagnostics, "Change request did not apply", perr)
			return
		}
	}

	meta, err := r.pd.Client.GetSecret(ctx, project, env, key)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the updated secret", err)
		return
	}
	next := plan
	applyComputed(&next, meta)
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
	storeMarker(ctx, resp.Private, nil, &resp.Diagnostics)
}

func (r *secretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.pd.Client.DeleteSecret(ctx, state.ProjectID.ValueString(), state.Environment.ValueString(), state.Key.ValueString(), state.ConfirmProduction.ValueBool())
	if err == nil || errors.Is(err, client.ErrNotFound) {
		return
	}
	var pending *client.Pending
	if !errors.As(err, &pending) {
		addAPIError(&resp.Diagnostics, "Could not delete the secret", err)
		return
	}
	perr := handlePending(ctx, r.pd.Client, pending, r.pd.ChangeRequestTimeout)
	var na *notApplied
	switch {
	case perr == nil:
	case errors.As(perr, &na):
		// Set nothing: the framework keeps the prior state and the resource stays managed.
		resp.Diagnostics.AddError("Change request queued", deleteQueuedMessage(na.ID))
	default:
		addAPIError(&resp.Diagnostics, "Change request did not apply", perr)
	}
}

func (r *secretResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		resp.Diagnostics.AddError("Invalid import id", "Use <project_id>:<environment>:<KEY>.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("key"), parts[2])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("confirm_production"), false)...)
}
