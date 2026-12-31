# A real PostgreSQL behind Azure's flexible server.
#
#   1. nimbus start --clouds azure          (in another terminal)
#   2. terraform init && terraform apply
#   3. sh verify.sh                          (or connect yourself, see below)
#   4. terraform destroy
#
# To connect, use any PostgreSQL client and the server's own name:
#
#   psql "host=$(terraform output -raw fqdn) user=ledger_admin dbname=ledger \
#         sslmode=verify-full sslrootcert=$HOME/.nimbus/certs/nimbus-ca.pem"
#
# As in Azure, nobody gets in until a firewall rule says so. A program on this
# machine is 127.0.0.1 to it, and one in a container is an Azure service.
#
# The database runs in a container of the stock postgres image, which is pulled
# when it is not there (postgres:15-alpine is 416 MB on disk).

terraform {
  required_version = ">= 1.5"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0"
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

# A lab password, for a server that only this machine can reach.
variable "admin_password" {
  type      = string
  default   = "Lab-only-Passw0rd"
  sensitive = true
}

# Set to a moment, such as 2026-12-26T10:00:00Z, to make a second server that
# holds what the first one held then.
variable "restore_to" {
  type    = string
  default = ""
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-nimbus-postgres"
  location = "eastus"
}

resource "azurerm_postgresql_flexible_server" "ledger" {
  name                   = "psql-ledger"
  resource_group_name    = azurerm_resource_group.rg.name
  location               = azurerm_resource_group.rg.location
  version                = "15"
  administrator_login    = "ledger_admin"
  administrator_password = var.admin_password
  sku_name               = "GP_Standard_D2s_v3"
  storage_mb             = 32768
  zone                   = "1"
  backup_retention_days  = 7
}

resource "azurerm_postgresql_flexible_server_firewall_rule" "here" {
  name             = "this-machine"
  server_id        = azurerm_postgresql_flexible_server.ledger.id
  start_ip_address = "127.0.0.1"
  end_ip_address   = "127.0.0.1"
}

# "Allow public access from any Azure service": 0.0.0.0 to 0.0.0.0. Here that
# is whatever runs in Nimbus, and any other container on this machine.
resource "azurerm_postgresql_flexible_server_firewall_rule" "services" {
  name             = "azure-services"
  server_id        = azurerm_postgresql_flexible_server.ledger.id
  start_ip_address = "0.0.0.0"
  end_ip_address   = "0.0.0.0"
}

resource "azurerm_postgresql_flexible_server_database" "ledger" {
  name      = "ledger"
  server_id = azurerm_postgresql_flexible_server.ledger.id
  charset   = "UTF8"
  collation = "en_US.utf8"
}

# Which extensions the administrator may create.
resource "azurerm_postgresql_flexible_server_configuration" "extensions" {
  name      = "azure.extensions"
  server_id = azurerm_postgresql_flexible_server.ledger.id
  value     = "PGCRYPTO"
}

# One that needs a restart, which azurerm asks for by itself.
resource "azurerm_postgresql_flexible_server_configuration" "connections" {
  name      = "max_connections"
  server_id = azurerm_postgresql_flexible_server.ledger.id
  value     = "60"

  depends_on = [azurerm_postgresql_flexible_server_configuration.extensions]
}

resource "azurerm_postgresql_flexible_server" "restored" {
  count                             = var.restore_to == "" ? 0 : 1
  name                              = "psql-restored"
  resource_group_name               = azurerm_resource_group.rg.name
  location                          = azurerm_resource_group.rg.location
  create_mode                       = "PointInTimeRestore"
  source_server_id                  = azurerm_postgresql_flexible_server.ledger.id
  point_in_time_restore_time_in_utc = var.restore_to
  zone                              = "1"

  lifecycle {
    ignore_changes = [administrator_login]
  }
}

resource "azurerm_postgresql_flexible_server_firewall_rule" "restored" {
  count            = var.restore_to == "" ? 0 : 1
  name             = "azure-services"
  server_id        = azurerm_postgresql_flexible_server.restored[0].id
  start_ip_address = "0.0.0.0"
  end_ip_address   = "0.0.0.0"
}

output "fqdn" {
  value = azurerm_postgresql_flexible_server.ledger.fqdn
}
