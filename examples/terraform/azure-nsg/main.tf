# Who reaches whom: network security groups between virtual machines.
#
# `db` has a group on its interface that lets the application security group
# `web` in on 5432, and nobody else:
#
#	terraform apply
#	nimbus ssh web   -- wget -qO- -T 3 http://10.42.1.20:5432   # hello from db
#	nimbus ssh other -- wget -qO- -T 3 http://10.42.1.20:5432   # timed out
#	nimbus ssh far   -- wget -qO- -T 3 http://10.42.1.10:5432   # hello from web, over the peering
#
#	terraform apply -var open=true    # and a lower number wins: now `other` too
#
# The subnet is private, so nothing on it reaches the internet until
# `-var nat=true` gives it a NAT gateway. Nimbus itself is reachable whatever the
# rules say, so identities and the client libraries go on working.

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

variable "open" {
  type        = bool
  default     = false
  description = "Whether a rule with a lower number opens the database to all."
}

variable "nat" {
  type        = bool
  default     = false
  description = "Whether the private subnet has a NAT gateway."
}

locals {
  vms = {
    web   = { ip = "10.42.1.10", subnet = azurerm_subnet.app.id }
    db    = { ip = "10.42.1.20", subnet = azurerm_subnet.app.id }
    other = { ip = "10.42.1.30", subnet = azurerm_subnet.app.id }
    far   = { ip = "10.43.1.10", subnet = azurerm_subnet.far.id }
  }
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-nimbus-nsg"
  location = "eastus"
}

resource "azurerm_virtual_network" "main" {
  name                = "vnet-main"
  address_space       = ["10.42.0.0/16"]
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_virtual_network" "far" {
  name                = "vnet-far"
  address_space       = ["10.43.0.0/16"]
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_virtual_network_peering" "to_far" {
  name                      = "to-far"
  resource_group_name       = azurerm_resource_group.rg.name
  virtual_network_name      = azurerm_virtual_network.main.name
  remote_virtual_network_id = azurerm_virtual_network.far.id
}

resource "azurerm_virtual_network_peering" "to_main" {
  name                      = "to-main"
  resource_group_name       = azurerm_resource_group.rg.name
  virtual_network_name      = azurerm_virtual_network.far.name
  remote_virtual_network_id = azurerm_virtual_network.main.id
}

resource "azurerm_subnet" "app" {
  name                            = "app"
  resource_group_name             = azurerm_resource_group.rg.name
  virtual_network_name            = azurerm_virtual_network.main.name
  address_prefixes                = ["10.42.1.0/24"]
  default_outbound_access_enabled = false
}

resource "azurerm_subnet" "far" {
  name                 = "far"
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.far.name
  address_prefixes     = ["10.43.1.0/24"]
}

resource "azurerm_application_security_group" "web" {
  name                = "asg-web"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_network_security_group" "db" {
  name                = "nsg-db"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  security_rule {
    name                                  = "postgres-from-web"
    priority                              = 200
    direction                             = "Inbound"
    access                                = "Allow"
    protocol                              = "Tcp"
    source_port_range                     = "*"
    source_application_security_group_ids = [azurerm_application_security_group.web.id]
    destination_port_range                = "5432"
    destination_address_prefix            = "*"
  }

  security_rule {
    name                       = "nobody-else"
    priority                   = 300
    direction                  = "Inbound"
    access                     = "Deny"
    protocol                   = "*"
    source_port_range          = "*"
    source_address_prefix      = "*"
    destination_port_range     = "*"
    destination_address_prefix = "*"
  }

  dynamic "security_rule" {
    for_each = var.open ? [1] : []
    content {
      name                       = "open"
      priority                   = 100
      direction                  = "Inbound"
      access                     = "Allow"
      protocol                   = "Tcp"
      source_port_range          = "*"
      source_address_prefix      = "VirtualNetwork"
      destination_port_ranges    = ["5432", "8000-8080"]
      destination_address_prefix = "*"
    }
  }
}

resource "azurerm_network_interface" "nic" {
  for_each            = local.vms
  name                = "nic-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  ip_configuration {
    name                          = "internal"
    subnet_id                     = each.value.subnet
    private_ip_address_allocation = "Static"
    private_ip_address            = each.value.ip
  }
}

resource "azurerm_network_interface_security_group_association" "db" {
  network_interface_id      = azurerm_network_interface.nic["db"].id
  network_security_group_id = azurerm_network_security_group.db.id
}

resource "azurerm_network_interface_application_security_group_association" "web" {
  network_interface_id          = azurerm_network_interface.nic["web"].id
  application_security_group_id = azurerm_application_security_group.web.id
}

resource "azurerm_public_ip" "nat" {
  count               = var.nat ? 1 : 0
  name                = "pip-nat"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  allocation_method   = "Static"
}

resource "azurerm_nat_gateway" "nat" {
  count               = var.nat ? 1 : 0
  name                = "nat"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_nat_gateway_public_ip_association" "nat" {
  count                = var.nat ? 1 : 0
  nat_gateway_id       = azurerm_nat_gateway.nat[0].id
  public_ip_address_id = azurerm_public_ip.nat[0].id
}

resource "azurerm_subnet_nat_gateway_association" "nat" {
  count          = var.nat ? 1 : 0
  subnet_id      = azurerm_subnet.app.id
  nat_gateway_id = azurerm_nat_gateway.nat[0].id
}

resource "azurerm_linux_virtual_machine" "vm" {
  for_each              = local.vms
  name                  = each.key
  location              = azurerm_resource_group.rg.location
  resource_group_name   = azurerm_resource_group.rg.name
  size                  = "Standard_B1s"
  admin_username        = "nimbus"
  network_interface_ids = [azurerm_network_interface.nic[each.key].id]

  # A throwaway key: azurerm wants one that can be read.
  admin_ssh_key {
    username   = "nimbus"
    public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFOZQv8spJwsKhE202zjRHC/h/0m10n5m9B4Yg2jaGS7 nimbus@local"
  }

  os_disk {
    caching              = "ReadWrite"
    storage_account_type = "Standard_LRS"
  }

  # A small image that has wget and nc.
  source_image_reference {
    publisher = "nimbus"
    offer     = "alpine"
    sku       = "3"
    version   = "latest"
  }

  custom_data = base64encode(<<-EOT
    #!/bin/sh
    (while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello from ${each.key}' | nc -l -p 5432 >/dev/null; done) &
  EOT
  )
}

output "addresses" {
  value = { for name, nic in azurerm_network_interface.nic : name => nic.private_ip_address }
}
