---
page_title: "ohapi_environment Resource - ohapi"
subcategory: ""
description: |-
  An ohapi environment.
---

# ohapi_environment (resource)

**Every argument replaces the environment. A replace is a destroy plus a create, and the destroy deletes every secret in the environment.** Terraform sends the environment name from state as `x-confirm-destroy`. The `-/+` line in the plan is the only prompt you see. A rename is a silent outage for every CLI, CI job and `.tf` file that uses the name, so the provider never renames.

Every project is created with `development`, `preview` and `production`. To manage one of them, import it. To create one is a `409`, by design.

## Example

```terraform
resource "ohapi_environment" "staging" {
  project_id = ohapi_project.app.id
  name       = "staging"
}
```

## Arguments

- `project_id` (String, required) The project id.
- `name` (String, required) Lowercase letters, numbers, dashes and underscores.

## Attributes

- `id` `<project_id>:<name>`.
- `environment_id` The environment id.

## Errors

- `422` on delete: dual control holds `production`. The header cannot override this.

## Import

```shell
terraform import ohapi_environment.staging <project id>:staging
```
