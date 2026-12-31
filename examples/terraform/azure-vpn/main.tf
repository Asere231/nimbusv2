# Two networks, joined by a VPN between their gateways, and a public address.
#
# Each side makes a connection to the other's gateway, and it is up when both
# have the same key:
#
#	terraform apply
#	nimbus ssh web -- wget -qO- -T 3 http://10.71.1.10:5432      # hello from db
#	nimbus ssh web -- wget -qO- -T 3 http://$(terraform output -raw db_public):5432
#	                                                             # hello from db, over the internet
#	az network vpn-connection show -g rg-nimbus-vpn -n web --query connectionStatus   # Connected
#
#	terraform apply -var key=another   # one side has it wrong: only the public address answers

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

variable "key" {
  type        = string
  default     = "one-key-for-both"
  description = "The shared key as `db`'s side has it."
}

locals {
  nets = {
    web = { range = "10.70", other = "db", key = "one-key-for-both" }
    db  = { range = "10.71", other = "web", key = var.key }
  }
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-nimbus-vpn"
  location = "eastus"
}

resource "azurerm_virtual_network" "net" {
  for_each            = local.nets
  name                = "vnet-${each.key}"
  address_space       = ["${each.value.range}.0.0/16"]
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_subnet" "app" {
  for_each             = local.nets
  name                 = "app"
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.net[each.key].name
  address_prefixes     = ["${each.value.range}.1.0/24"]
}

resource "azurerm_subnet" "gateway" {
  for_each             = local.nets
  name                 = "GatewaySubnet" # it has to be called that
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.net[each.key].name
  address_prefixes     = ["${each.value.range}.255.0/27"]
}

resource "azurerm_public_ip" "gateway" {
  for_each            = local.nets
  name                = "pip-vgw-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  allocation_method   = "Static"
}

resource "azurerm_virtual_network_gateway" "gateway" {
  for_each            = local.nets
  name                = "vgw-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  type                = "Vpn"
  vpn_type            = "RouteBased"
  sku                 = "VpnGw1"

  ip_configuration {
    name                 = "gateway"
    subnet_id            = azurerm_subnet.gateway[each.key].id
    public_ip_address_id = azurerm_public_ip.gateway[each.key].id
  }
}

resource "azurerm_virtual_network_gateway_connection" "to" {
  for_each                        = local.nets
  name                            = each.key
  location                        = azurerm_resource_group.rg.location
  resource_group_name             = azurerm_resource_group.rg.name
  type                            = "Vnet2Vnet"
  virtual_network_gateway_id      = azurerm_virtual_network_gateway.gateway[each.key].id
  peer_virtual_network_gateway_id = azurerm_virtual_network_gateway.gateway[each.value.other].id
  shared_key                      = each.value.key
}

resource "azurerm_public_ip" "vm" {
  for_each            = local.nets
  name                = "pip-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  allocation_method   = "Static"
}

resource "azurerm_network_interface" "nic" {
  for_each            = local.nets
  name                = "nic-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  ip_configuration {
    name                          = "internal"
    subnet_id                     = azurerm_subnet.app[each.key].id
    private_ip_address_allocation = "Static"
    private_ip_address            = "${each.value.range}.1.10"
    public_ip_address_id          = azurerm_public_ip.vm[each.key].id
  }
}

# Nobody reaches a public address until a rule says so.
resource "azurerm_network_security_group" "db" {
  name                = "nsg-db"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  security_rule {
    name                       = "web-over-the-internet"
    priority                   = 200
    direction                  = "Inbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_port_range          = "*"
    source_address_prefix      = azurerm_public_ip.vm["web"].ip_address
    destination_port_range     = "5432"
    destination_address_prefix = "*"
  }
}

resource "azurerm_network_interface_security_group_association" "db" {
  network_interface_id      = azurerm_network_interface.nic["db"].id
  network_security_group_id = azurerm_network_security_group.db.id
}

resource "azurerm_linux_virtual_machine" "vm" {
  for_each              = local.nets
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

output "db_public" {
  value = azurerm_public_ip.vm["db"].ip_address
}
