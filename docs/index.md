---
page_title: "ohapi Provider"
subcategory: ""
description: |-
  Manage ohapi projects, environments and secrets.
---

# ohapi provider

Use this provider to manage ohapi projects, environments and secrets with Terraform.

`terraform init` downloads the provider from the Terraform Registry and verifies its signature.

## Example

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

## Arguments

- `api_url` (String, optional) The ohapi server. If you do not set it, the provider uses `OHAPI_API_URL`, then `https://ohapi.dev`. The provider refuses plain `http://`, except for `127.0.0.1`, `localhost` and `[::1]`. The provider never follows a redirect.
- `token` (String, optional, sensitive) An ohapi API key. If you do not set it, the provider uses `OHAPI_TOKEN`.
- `change_request_timeout` (String, optional) A Go duration, for example `"10m"`. **This is how long a write waits for a second admin to approve a dual-control change request.** The default is `"0s"`: the apply fails at once when a write is queued. The maximum is `1h`.

## Dual control

An organization can require a second admin to approve every change to `production`. A queued write answers `202`, and the change is not live until it is approved. Approval is possible only in the dashboard.

- With `change_request_timeout = "0s"`, a queued write fails the apply and tells you the change request id.
- With a longer timeout, the provider checks the change request every 5 seconds until it is applied, rejected or cancelled.
- While a change request is `PENDING`, do not apply again. A second apply files a new request. If you are an admin, it cancels the first request.
- Use `data.ohapi_organization.<name>.require_dual_control_on_production` to see this before you plan.

## Secrets in state

`ohapi_secret.value` is stored in the Terraform state file. Use `value_wo` to keep a value out of state (Terraform 1.11 or later).
