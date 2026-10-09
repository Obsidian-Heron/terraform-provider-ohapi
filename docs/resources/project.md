---
page_title: "ohapi_project Resource - ohapi"
subcategory: ""
description: |-
  An ohapi project.
---

# ohapi_project (resource)

A project holds environments, and environments hold secrets.

**A project delete deletes every environment and secret in it.** Terraform sends the project slug from state as `x-confirm-destroy`. The `destroy` line in the plan is the only prompt you see.

## Example

```terraform
resource "ohapi_project" "app" {
  organization_id = data.ohapi_organization.main.id
  name            = "App"
  slug            = "app"
}
```

## Arguments

- `organization_id` (String, required) The organization id. A change replaces the project.
- `name` (String, required) The display name.
- `slug` (String, required) Lowercase letters, numbers and dashes. See "Slug changes".

## Attributes

- `id` The project id.
- `created_at` When the project was created.

## Slug changes

A slug change is a delete-and-recreate in AWS Secrets Manager. The AWS name is `<namePrefix>/<projectSlug>/<environmentName>/<KEY>`. A slug change does not start a sync. The next secret write in an environment pushes that environment under the new prefix and deletes the secrets that ohapi owns under the old names. Every consumer that holds an old ARN breaks, one environment at a time. An environment that nobody writes to keeps the old names. The provider does not replace the project on a slug change, because a replace deletes its secrets.

## Errors

- `409` on create: a project with that slug exists in the organization. Import it. Use `data.ohapi_project` to find its id.
- `422` on delete: dual control holds `production`. The header cannot override this. An admin must turn dual control off first.

## Import

```shell
terraform import ohapi_project.app <project id>
```
