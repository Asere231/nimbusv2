# A Key Vault secret that renews itself.
#
# Key Vault rotates KEYS by itself and never secrets: no version of its API has
# a call for it, because a vault cannot know where else a password is used.
# Azure's way is made of three parts, and this is all of them
# (learn.microsoft.com/azure/key-vault/secrets/tutorial-rotation):
#
#   1. thirty days before a secret ends, the vault says SecretNearExpiry;
#   2. Event Grid passes that on to a function;
#   3. the function makes a new value and stores it as a new version.
#
# Nobody gives the function a password for the vault. It has a managed identity,
# the vault's role assignment names that identity, and the platform hands the
# code a token for it (handler/rotate/__init__.py).
#
# Running it:
#
#   1. nimbus start --clouds azure --enforce-iam     (in another terminal)
#   2. cd handler
#      pip install --target .python_packages/lib/site-packages -r requirements.txt
#      cd ..
#   3. docker pull mcr.microsoft.com/azure-functions/python:4-python3.11
#      (once, while online; about 1.5 GB)
#   4. terraform init && terraform apply
#   5. az keyvault secret list-versions --vault-name kv-nimbus-rotate -n db-password
#        -> within a minute there are two: the one Terraform wrote, which ends in
#           twenty days, and the function's, which ends in ninety
#   6. terraform plan      -> no changes
#   7. terraform destroy

terraform {
  required_version = ">= 1.5"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0"
    }
    archive = {
      source  = "hashicorp/archive"
      version = "~> 2.4"
    }
  }
}

provider "azurerm" {
  features {}

  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000001"
  client_id       = "00000000-0000-0000-0000-000000000002"
  client_secret   = "nimbus"

  resource_provider_registrations = "none"
  metadata_host                   = var.nimbus_host
}

variable "nimbus_host" {
  type    = string
  default = "localhost:4701"
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-nimbus-rotation"
  location = "eastus"
}

resource "azurerm_key_vault" "kv" {
  name                       = "kv-nimbus-rotate"
  resource_group_name        = azurerm_resource_group.rg.name
  location                   = azurerm_resource_group.rg.location
  tenant_id                  = "00000000-0000-0000-0000-000000000001"
  sku_name                   = "standard"
  rbac_authorization_enabled = true
}

# --- the function -----------------------------------------------------------

resource "azurerm_storage_account" "fn" {
  name                     = "stnimbusrotation"
  resource_group_name      = azurerm_resource_group.rg.name
  location                 = azurerm_resource_group.rg.location
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_service_plan" "fn" {
  name                = "asp-nimbus-rotation"
  resource_group_name = azurerm_resource_group.rg.name
  location            = azurerm_resource_group.rg.location
  os_type             = "Linux"
  sku_name            = "Y1"
}

data "archive_file" "handler" {
  type        = "zip"
  source_dir  = "${path.module}/handler"
  output_path = "${path.module}/handler.zip"
}

resource "azurerm_linux_function_app" "fn" {
  name                = "fn-nimbus-rotation"
  resource_group_name = azurerm_resource_group.rg.name
  location            = azurerm_resource_group.rg.location
  service_plan_id     = azurerm_service_plan.fn.id

  storage_account_name       = azurerm_storage_account.fn.name
  storage_account_access_key = azurerm_storage_account.fn.primary_access_key

  # Who the code is. It is what the role assignment below names.
  identity {
    type = "SystemAssigned"
  }

  site_config {
    application_stack {
      python_version = "3.11"
    }
  }

  app_settings = {
    VAULT_URI = azurerm_key_vault.kv.vault_uri
  }

  zip_deploy_file = data.archive_file.handler.output_path
}

# Read and write secrets in this one vault, and nothing else.
resource "azurerm_role_assignment" "fn" {
  scope                = azurerm_key_vault.kv.id
  role_definition_name = "Key Vault Secrets Officer"
  principal_id         = azurerm_linux_function_app.fn.identity[0].principal_id
}

# --- the event --------------------------------------------------------------

resource "azurerm_eventgrid_system_topic" "kv" {
  name                = "kv-events"
  resource_group_name = azurerm_resource_group.rg.name
  location            = azurerm_resource_group.rg.location
  source_resource_id  = azurerm_key_vault.kv.id
  topic_type          = "Microsoft.KeyVault.vaults"
}

resource "azurerm_eventgrid_system_topic_event_subscription" "rotate" {
  name                 = "rotate"
  system_topic         = azurerm_eventgrid_system_topic.kv.name
  resource_group_name  = azurerm_resource_group.rg.name
  included_event_types = ["Microsoft.KeyVault.SecretNearExpiry"]

  azure_function_endpoint {
    function_id = "${azurerm_linux_function_app.fn.id}/functions/rotate"
  }
}

# --- the secret -------------------------------------------------------------

# Twenty days left is less than thirty, so the event comes at once. After that
# the function owns the value, which is why Terraform must not put its own back.
resource "azurerm_key_vault_secret" "db" {
  name            = "db-password"
  key_vault_id    = azurerm_key_vault.kv.id
  value           = "the-first-password"
  expiration_date = timeadd(plantimestamp(), "480h")

  lifecycle {
    ignore_changes = [value, expiration_date]
  }

  depends_on = [
    azurerm_role_assignment.fn,
    azurerm_eventgrid_system_topic_event_subscription.rotate,
  ]
}

output "versions" {
  value = "az keyvault secret list-versions --vault-name ${azurerm_key_vault.kv.name} -n db-password -o table"
}
