package provider

import (
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

const anotherMembersChange = "Another member's change to"

// addAPIError reports a failed call. Only the server's own `{error}` text is quoted — it names a
// constraint, never a value — and never a request or response body.
func addAPIError(diags *diag.Diagnostics, summary string, err error) {
	detail := err.Error()
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Status == 422 && strings.HasPrefix(apiErr.Message, anotherMembersChange) {
		detail += ". Do not retry; ask them or an admin to cancel it first."
	}
	diags.AddError(summary, detail)
}

func stringPtr(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	return &s
}

func stringValue(p *string) types.String {
	if p == nil {
		return types.StringNull()
	}
	return types.StringValue(*p)
}
