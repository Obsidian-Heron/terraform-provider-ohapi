---
page_title: "ohapi_secret_value Data Source - ohapi"
subcategory: ""
description: |-
  Reads a secret's value.
---

# ohapi_secret_value (data source)

**Every plan and every refresh that reads this data source writes one READ audit row that names the key.**

**The value is stored in the state file and in every saved plan file. Sensitive hides it from the console, not from the backend.**

Use this data source only when another system must read a value. The `ohapi_secret` resource never needs it. For the audit test, see `verify:api` in the ohapi repository.

An expired secret is an error.

## Example

```terraform
data "ohapi_secret_value" "db" {
  project_id  = data.ohapi_project.app.id
  environment = "development"
  key         = "DATABASE_URL"
}
```

## Arguments

`project_id`, `environment` and `key` (all required).

## Attributes

- `value` (sensitive) The value. A reference such as `${OTHER}` is replaced with the value of `OTHER`.
- `is_reference` True if the stored value holds placeholders.
- `resolved` True if the provider received a resolved value.
- `value_type`, `expires_at`.
