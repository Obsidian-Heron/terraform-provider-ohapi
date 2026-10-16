# terraform-provider-ohapi

A Terraform provider for [ohapi](https://ohapi.dev). It manages projects, environments and secrets through the ohapi machine API (`/api/v1`).

## Use the provider

```terraform
terraform {
  required_providers {
    ohapi = {
      source  = "obsidian-heron/ohapi"
      version = "~> 0.1"
    }
  }
}

provider "ohapi" {
  # api_url and token come from OHAPI_API_URL and OHAPI_TOKEN.
}
```

| Argument | Environment variable | Meaning |
| --- | --- | --- |
| `api_url` | `OHAPI_API_URL` | The ohapi server. The default is `https://ohapi.dev`. |
| `token` | `OHAPI_TOKEN` | An ohapi API key. Mark it as sensitive. |
| `change_request_timeout` | none | How long a write waits for approval. The default is `"0s"`. |

## Resources and data sources

| Name | Purpose |
| --- | --- |
| `ohapi_project` | A project. |
| `ohapi_environment` | An environment in a project. |
| `ohapi_secret` | A secret in an environment. |
| `ohapi_organizations`, `ohapi_organization` | Find organizations. |
| `ohapi_project` (data) | Find a project by id, or by organization and slug. |
| `ohapi_secret_value` (data) | Read a value. This writes an audit row. |

The files in [`docs/`](docs/) describe each one. [`examples/basic`](examples/basic) is a working configuration.

## Develop and test

You need Go and Terraform 1.11 or later.

Unit tests run the provider through the Terraform binary against a fake server. They need no ohapi server.

```shell
go vet ./...
go test ./...
```

Acceptance tests run against a real ohapi server. Do not use a production server. Set these variables:

| Variable | Meaning |
| --- | --- |
| `TF_ACC` | Set to `1`. Without it, the acceptance tests are skipped. |
| `OHAPI_API_URL` | The server, for example `http://127.0.0.1:3000`. |
| `OHAPI_TOKEN` | An API key that can write to the test organizations. |
| `OHAPI_ORGANIZATION_ID` | An organization with dual control off. |
| `OHAPI_DUAL_CONTROL_ORGANIZATION_ID` | An organization with dual control on. |
| `OHAPI_DUAL_CONTROL_PROJECT_ID` | A project in that organization. It must have a `production` environment and a secret named `A7_LIVE`. |

```shell
TF_ACC=1 go test ./internal/provider -run TestAcc -v -timeout 20m
```

The `scripts/` directory holds tooling for the upstream repository (see below). It needs Docker and the upstream development server. You do not need it.

## Contribute

Development happens upstream. This repository is a mirror. Pull requests are not merged here. Open an issue to report a bug or to ask for a change.

To report a security problem, send an email to security@ohapi.dev. Do not open a public issue.

## Secrets in state

`ohapi_secret.value` is stored in the Terraform state file. Encrypt your state backend. To keep a value out of state, use `value_wo` with `value_wo_version`. Write-only attributes need Terraform 1.11 or later.

## Production and dual control

- Set `confirm_production = true` on a secret in an environment named `production`.
- If the organization requires dual control, a write to `production` is queued. Set `change_request_timeout` on the provider to wait for approval. The default `"0s"` fails the apply at once.
- While a change request is `PENDING`, do not apply again.
- A Terraform-created production secret under dual control costs two approvals. An imported one costs one.
- Approval is possible only in the dashboard.

## Import

```shell
terraform import ohapi_project.app <project id>
terraform import ohapi_environment.staging <project id>:staging
terraform import ohapi_secret.db <project id>:development:DATABASE_URL
```

The provider never takes over an existing object by itself. A `409` on create names the import command.
