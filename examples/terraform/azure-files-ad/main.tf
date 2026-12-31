# A file share whose users are an Active Directory domain's.
#
# The domain is a container of your own (dc/), as a company's domain controller
# would be a machine of theirs. A user of it logs in there, gets a Kerberos ticket
# for the storage account, and mounts the share with that: no account key. Nimbus
# opens the ticket with the key that the account shares with the domain, reads the
# user's groups in it, and asks the file's own permissions.
#
#	./verify.sh          # makes the domain, applies this, and shows who may do what
#	./verify.sh down     # destroys both
#
# On Windows run it in Git Bash. The script is what Microsoft's AzFilesHybrid
# module does on a real domain (Join-AzStorageAccount): an object for the account
# in the domain, with one of the account's Kerberos keys as its password.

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

  metadata_host   = var.nimbus_host
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000001"
  client_id       = "00000000-0000-0000-0000-000000000002"
  client_secret   = "nimbus"

  resource_provider_registrations = "none"
}

variable "nimbus_host" {
  type        = string
  default     = "localhost:4701"
  description = "Nimbus's Azure port."
}

variable "domain_sid" { type = string }
variable "domain_guid" { type = string }
variable "storage_sid" { type = string }

variable "permission" {
  type        = string
  default     = "StorageFileDataSmbShareContributor"
  description = "The most that any user of the domain may do in the shares, whatever a file's permissions say. None lets nobody in."
}

resource "azurerm_resource_group" "main" {
  name     = "rg-files-ad"
  location = "eastus"
}

resource "azurerm_storage_account" "main" {
  name                     = "stnimbuscorp"
  resource_group_name      = azurerm_resource_group.main.name
  location                 = azurerm_resource_group.main.location
  account_tier             = "Standard"
  account_replication_type = "LRS"

  azure_files_authentication {
    directory_type                 = "AD"
    default_share_level_permission = var.permission

    active_directory {
      domain_name         = "corp.test"
      netbios_domain_name = "CORP"
      forest_name         = "corp.test"
      domain_sid          = var.domain_sid
      domain_guid         = var.domain_guid
      storage_sid         = var.storage_sid
    }
  }
}

resource "azurerm_storage_share" "docs" {
  name               = "docs"
  storage_account_id = azurerm_storage_account.main.id
  quota              = 1
}

output "account_id" {
  value = azurerm_storage_account.main.id
}

output "account_key" {
  value     = azurerm_storage_account.main.primary_access_key
  sensitive = true
}

# stnimbuscorp.file.core.nimbus.localhost: the name in every ticket.
output "file_host" {
  value = split(":", azurerm_storage_account.main.primary_file_host)[0]
}
