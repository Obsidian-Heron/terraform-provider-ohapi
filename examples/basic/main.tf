terraform {
  required_providers {
    ohapi = {
      source = "obsidian-heron/ohapi"
    }
  }
}

# api_url and token come from OHAPI_API_URL and OHAPI_TOKEN.
provider "ohapi" {}

variable "organization_id" {
  type        = string
  description = "The ohapi organization id. Find it with data.ohapi_organizations."
}

resource "ohapi_project" "app" {
  organization_id = var.organization_id
  name            = "Basic example"
  slug            = "basic-example"
}

resource "ohapi_environment" "staging" {
  project_id = ohapi_project.app.id
  name       = "staging"
}

# A secret kept in state (sensitive). Use value_wo to keep it out of state.
resource "ohapi_secret" "database_url" {
  project_id  = ohapi_project.app.id
  environment = ohapi_environment.staging.name
  key         = "DATABASE_URL"
  value       = "postgres://app:example@db.internal/app"
}

resource "ohapi_secret" "token" {
  project_id       = ohapi_project.app.id
  environment      = "development"
  key              = "API_TOKEN"
  value_wo         = "example-token-value"
  value_wo_version = 1
}
