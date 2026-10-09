---
page_title: "ohapi_project Data Source - ohapi"
subcategory: ""
description: |-
  One project, by id or by organization and slug.
---

# ohapi_project (data source)

## Example

```terraform
data "ohapi_project" "app" {
  organization_id = data.ohapi_organization.main.id
  slug            = "app"
}
```

## Arguments

Set exactly one of `id` and `slug`. `slug` requires `organization_id`. A slug alone is refused: project slugs are unique in one organization, not globally.

## Attributes

`name`, `role`, and `environments` (a list of `id` and `name`).
