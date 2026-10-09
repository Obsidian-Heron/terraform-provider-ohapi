---
page_title: "ohapi_organization Data Source - ohapi"
subcategory: ""
description: |-
  One organization, by id or slug.
---

# ohapi_organization (data source)

## Example

```terraform
data "ohapi_organization" "main" {
  slug = "acme"
}
```

## Arguments

Set exactly one of `id` and `slug`. If no organization matches, or the key cannot reach it, the read fails.

## Attributes

`name`, `role`, `require_dual_control_on_production` and `production_approval_quorum`. When `require_dual_control_on_production` is `true`, a write to `production` is queued for a second admin.
