---
page_title: "ohapi_organizations Data Source - ohapi"
subcategory: ""
description: |-
  Every organization the API key's owner belongs to.
---

# ohapi_organizations (data source)

## Example

```terraform
data "ohapi_organizations" "all" {}
```

## Attributes

- `organizations` A list. Each item has `id`, `name`, `slug`, `role`, `require_dual_control_on_production` and `production_approval_quorum`.
