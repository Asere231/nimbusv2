# A storage account and a key vault that deny everybody but whom a rule names.
#
# Three machines ask for the same blob. One is in a subnet that a rule names, one leaves
# by a NAT gateway whose address a rule names, and no rule names the third:
#
#	terraform apply
#	nimbus ssh subnet  -- /ask     # the blob
#	nimbus ssh address -- /ask     # the blob
#	nimbus ssh nobody  -- /ask     # 403 Forbidden
#
#	terraform apply -var action=Allow   # nobody is asked: all three have it
#
# This computer is let in whatever the rules say, or Terraform could not make the
# container. Start Nimbus with --internet-address 203.0.113.10 and it is asked too.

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

variable "action" {
  type        = string
  default     = "Deny"
  description = "What happens to a caller that no rule names."
}

locals {
  machines = {
    subnet  = { range = "10.80.1", endpoints = ["Microsoft.Storage", "Microsoft.KeyVault"] }
    address = { range = "10.80.2", endpoints = [] }
    nobody  = { range = "10.80.3", endpoints = [] }
  }
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-nimbus-firewall"
  location = "eastus"
}

resource "azurerm_virtual_network" "net" {
  name                = "vnet"
  address_space       = ["10.80.0.0/16"]
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_subnet" "of" {
  for_each             = local.machines
  name                 = each.key
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.net.name
  address_prefixes     = ["${each.value.range}.0/24"]
  service_endpoints    = each.value.endpoints
}

# Whoever leaves by this has its address.
resource "azurerm_public_ip" "nat" {
  name                = "pip-nat"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  allocation_method   = "Static"
}

resource "azurerm_nat_gateway" "nat" {
  name                = "nat"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  sku_name            = "Standard"
}

resource "azurerm_nat_gateway_public_ip_association" "nat" {
  nat_gateway_id       = azurerm_nat_gateway.nat.id
  public_ip_address_id = azurerm_public_ip.nat.id
}

resource "azurerm_subnet_nat_gateway_association" "nat" {
  subnet_id      = azurerm_subnet.of["address"].id
  nat_gateway_id = azurerm_nat_gateway.nat.id
}

resource "azurerm_storage_account" "st" {
  name                            = "stnimbusfirewall"
  resource_group_name             = azurerm_resource_group.rg.name
  location                        = azurerm_resource_group.rg.location
  account_tier                    = "Standard"
  account_replication_type        = "LRS"
  allow_nested_items_to_be_public = true

  network_rules {
    default_action             = var.action
    virtual_network_subnet_ids = [azurerm_subnet.of["subnet"].id]
    ip_rules                   = [azurerm_public_ip.nat.ip_address]
  }
}

resource "azurerm_storage_container" "public" {
  name                  = "public"
  storage_account_id    = azurerm_storage_account.st.id
  container_access_type = "blob" # so that only the network is asked
}

resource "azurerm_storage_blob" "hello" {
  name                   = "hello.txt"
  storage_account_name   = azurerm_storage_account.st.name
  storage_container_name = azurerm_storage_container.public.name
  type                   = "Block"
  source_content         = "the blob\n"
}

resource "azurerm_key_vault" "kv" {
  name                       = "kv-nimbus-firewall"
  resource_group_name        = azurerm_resource_group.rg.name
  location                   = azurerm_resource_group.rg.location
  tenant_id                  = "00000000-0000-0000-0000-000000000001"
  sku_name                   = "standard"
  rbac_authorization_enabled = true

  network_acls {
    default_action             = var.action
    bypass                     = "AzureServices"
    virtual_network_subnet_ids = [azurerm_subnet.of["subnet"].id]
    ip_rules                   = ["${azurerm_public_ip.nat.ip_address}/32"]
  }
}

resource "azurerm_network_interface" "nic" {
  for_each            = local.machines
  name                = "nic-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  ip_configuration {
    name                          = "internal"
    subnet_id                     = azurerm_subnet.of[each.key].id
    private_ip_address_allocation = "Dynamic"
  }
}

resource "azurerm_linux_virtual_machine" "vm" {
  for_each              = local.machines
  name                  = each.key
  resource_group_name   = azurerm_resource_group.rg.name
  location              = azurerm_resource_group.rg.location
  size                  = "Standard_B1s"
  admin_username        = "azureuser"
  network_interface_ids = [azurerm_network_interface.nic[each.key].id]

  admin_ssh_key {
    username   = "azureuser"
    public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFOZQv8spJwsKhE202zjRHC/h/0m10n5m9B4Yg2jaGS7 nimbus@local"
  }

  os_disk {
    caching              = "ReadWrite"
    storage_account_type = "Standard_LRS"
  }

  # An offer that Nimbus runs Alpine Linux for, which has wget.
  source_image_reference {
    publisher = "nimbus"
    offer     = "alpine"
    sku       = "3"
    version   = "latest"
  }

  custom_data = base64encode(<<-SH
    #!/bin/sh
    cat > /ask <<'END'
    #!/bin/sh
    wget -qO- -T 5 --no-check-certificate ${azurerm_storage_blob.hello.url} 2>&1
    END
    chmod 755 /ask
  SH
  )

  depends_on = [azurerm_subnet_nat_gateway_association.nat, azurerm_key_vault.kv]
}

output "leaves_as" {
  value = azurerm_public_ip.nat.ip_address
}
