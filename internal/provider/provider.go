// Package provider is the Terraform provider for ohapi.
package provider

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

const maxChangeRequestTimeout = time.Hour

var _ provider.Provider = &ohapiProvider{}

type ohapiProvider struct{ version string }

// New returns the provider constructor providerserver wants.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &ohapiProvider{version: version} }
}

// providerData is what Configure hands to every resource and data source.
type providerData struct {
	Client               *client.Client
	ChangeRequestTimeout time.Duration
}

type providerModel struct {
	APIURL               types.String `tfsdk:"api_url"`
	Token                types.String `tfsdk:"token"`
	ChangeRequestTimeout types.String `tfsdk:"change_request_timeout"`
}

func (p *ohapiProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "ohapi"
	resp.Version = p.version
}

func (p *ohapiProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manage ohapi projects, environments and secrets.",
		Attributes: map[string]schema.Attribute{
			"api_url": schema.StringAttribute{
				Optional:    true,
				Description: "The ohapi server. Defaults to the OHAPI_API_URL environment variable, then https://ohapi.dev. Plain http is refused except for 127.0.0.1, localhost and [::1].",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "An ohapi API key. Defaults to the OHAPI_TOKEN environment variable.",
			},
			"change_request_timeout": schema.StringAttribute{
				Optional: true,
				Description: "A Go duration (for example \"10m\"). How long a write waits for a second admin to approve a dual-control change request. " +
					"\"0s\" (the default) fails the apply at once when a write is queued. The maximum is 1h.",
			},
		},
	}
}

func (p *ohapiProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, v := range map[string]types.String{"api_url": config.APIURL, "token": config.Token, "change_request_timeout": config.ChangeRequestTimeout} {
		if v.IsUnknown() {
			resp.Diagnostics.AddError("Unknown "+name, "The provider cannot be configured with a value that is not known until apply. Set "+name+" to a known value or use its environment variable.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	apiURL := config.APIURL.ValueString()
	if config.APIURL.IsNull() {
		apiURL = os.Getenv("OHAPI_API_URL")
		if apiURL == "" {
			apiURL = client.DefaultAPIURL
		}
	}
	token := config.Token.ValueString()
	if config.Token.IsNull() {
		token = os.Getenv("OHAPI_TOKEN")
	}
	if token == "" {
		resp.Diagnostics.AddError("Missing ohapi token", "Set the token provider argument or the OHAPI_TOKEN environment variable.")
		return
	}

	var timeout time.Duration
	if !config.ChangeRequestTimeout.IsNull() {
		d, err := time.ParseDuration(config.ChangeRequestTimeout.ValueString())
		if err != nil || d < 0 {
			resp.Diagnostics.AddError("Invalid change_request_timeout", "Use a non-negative Go duration such as \"0s\" or \"10m\".")
			return
		}
		if d > maxChangeRequestTimeout {
			resp.Diagnostics.AddError("Invalid change_request_timeout", fmt.Sprintf("The maximum is %s.", maxChangeRequestTimeout))
			return
		}
		timeout = d
	}

	c, err := client.New(apiURL, token, p.version)
	if err != nil {
		// client.New never puts the token or URL userinfo in its errors.
		resp.Diagnostics.AddAttributeError(path.Root("api_url"), "Invalid api_url", err.Error())
		return
	}
	tflog.Debug(ctx, "configured the ohapi client")

	data := &providerData{Client: c, ChangeRequestTimeout: timeout}
	resp.ResourceData = data
	resp.DataSourceData = data
}

func (p *ohapiProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewProjectResource, NewEnvironmentResource, NewSecretResource}
}

func (p *ohapiProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewOrganizationsDataSource, NewOrganizationDataSource, NewProjectDataSource, NewSecretValueDataSource,
	}
}

// providerDataFrom unpacks ProviderData in Configure of a resource or data source. nil means the
// provider is not configured yet (validation), which is not an error.
func providerDataFrom(raw any, diags *diag.Diagnostics) *providerData {
	if raw == nil {
		return nil
	}
	data, ok := raw.(*providerData)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("Expected *providerData, got %T.", raw))
		return nil
	}
	return data
}
