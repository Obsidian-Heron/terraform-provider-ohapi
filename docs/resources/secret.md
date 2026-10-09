---
page_title: "ohapi_secret Resource - ohapi"
subcategory: ""
description: |-
  A secret in an ohapi environment.
---

# ohapi_secret (resource)

A secret in one environment of one project.

**`value` is stored in the Terraform state file.** Sensitive hides it from the console, not from the state backend. Use `value_wo` to keep it out of state.

Read never fetches the value. It reads metadata, writes no audit row, and compares `version`. Every value write adds one to `version`. A direct metadata write adds none. An approved dual-control metadata change adds one. If `version` is not the one in state, someone changed the value outside Terraform, and the next plan shows an update on `value` (or `value_wo_version`). Apply sends the configured value again.

## Example

```terraform
resource "ohapi_secret" "database_url" {
  project_id  = ohapi_project.app.id
  environment = "development"
  key         = "DATABASE_URL"
  value       = var.database_url
}

resource "ohapi_secret" "api_token" {
  project_id       = ohapi_project.app.id
  environment      = "development"
  key              = "API_TOKEN"
  value_wo         = var.api_token # never in plan or state; Terraform 1.11 or later
  value_wo_version = 1             # change the number to send value_wo again
}
```

## Arguments

- `project_id`, `environment`, `key` (String, required) The natural key. A change replaces the secret. The key must look like an environment variable name.
- `value` (String, sensitive) The value. Set exactly one of `value` and `value_wo`.
- `value_wo` (String, write-only) The value, kept out of plan and state. It needs Terraform 1.11 or later, and it requires `value_wo_version`, so that a change made outside Terraform shows in the plan.
- `value_wo_version` (Number) Change it to send `value_wo` again. It requires `value_wo`.
- `value_type` (String) `STRING`, `JSON`, `PASSWORD` or `CERTIFICATE`. Create sends `STRING` if you set nothing. The server checks the value against the type: `PASSWORD` needs 8 characters or more, `JSON` must parse, `CERTIFICATE` must hold PEM `BEGIN` and `END` lines. The provider shows the server's `422` text as it is. A change of type sends the value again and adds a version.
- `format_regex` (String) A regular expression the value must match. The server judges the pattern, not the provider.
- `rotation_due_at`, `expires_at` (String) RFC 3339 times.
- `note` (String) A note sent with every write. The provider never reads it back. A change to `note` alone sends no request.
- `confirm_production` (Boolean) Set it to `true` to send `x-confirm-production`. A write to an environment named `production` is refused without it. A change to this argument alone sends no request.

**An argument that you leave unset is sent as `null`, and `null` clears the value.** `format_regex`, `rotation_due_at` and `expires_at` that someone set in the dashboard are cleared by the next apply. Config is the source of truth.

## Attributes

- `id` `<project_id>:<environment>:<KEY>`.
- `secret_id`, `version`, `is_reference`, `updated_at` From the metadata read.

## Which request does an update send

| Change | Request |
| --- | --- |
| `value`, `value_wo_version` or `value_type` | `PUT` with the full body |
| Only `rotation_due_at`, `expires_at` or `format_regex` | `PATCH` (adds no version) |
| Only `note` or `confirm_production` | none |

## Dual control

If the organization requires dual control, a write to `production` answers `202` and is queued. The change is not live. See the provider page for `change_request_timeout`.

- **Create:** the apply fails and no state is saved. While the request is `PENDING`, do not apply again. After approval, import the secret. The first apply after the import sends the value again and is queued once more. A Terraform-created production secret costs two approvals.
- **Update (`PUT` or `PATCH`):** the apply fails. State holds the configured value with a marker, and the next plan is clean with a warning. This is not converged. After approval, `terraform apply` confirms there are no changes. If the request is rejected or cancelled, the next plan shows the update again. A queued `PATCH` that is approved also adds a version.
- **Delete:** the apply fails and the secret stays in state. After approval, the next refresh removes it.
- A `422` that says "Another member's change to KEY is awaiting approval" is another member's pending request. A member cannot replace it. Do not retry. Ask them or an admin to cancel it.
- A queued `PATCH` is refused with `422` if the stored value no longer matches its own `format_regex`.

A plan is clean while a change request is pending. A pipeline that checks only the number of changes calls this converged. Check for the apply failure and the warning.

## Import

```shell
terraform import ohapi_secret.database_url <project id>:development:DATABASE_URL
```

After an import, the first plan shows an update on `value`, because Terraform cannot know the live value. It also shows `format_regex`, `rotation_due_at` and `expires_at` going to `null` if your config omits them and the dashboard set them. Copy those values from the plan into your config before you apply. Under dual control, the first apply after an import is a `202`: it sends an identical value again.
