# A managed disk that outlives the virtual machine it is on.
#
# The machine is a real one (the tag nimbus-vm), because a container has no block
# devices: to one of those a disk is attached in name only, and says so.
# `nimbus vm get ubuntu-24.04` downloads its system once.
#
#   terraform init && terraform apply
#   nimbus ssh vm-disk -- lsblk
#   nimbus ssh vm-disk -- cat /data/begun
#
# Then replace the machine and look again. What is on the disk is still there, and
# the script does not make another file system over it:
#
#   terraform apply -replace=azurerm_linux_virtual_machine.vm
#   nimbus ssh vm-disk -- cat /data/begun          # two lines
#
# Make it larger with -var data_gb=20: `resize2fs` in the machine then makes the
# file system as large, as on Azure.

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

variable "data_gb" {
  type    = number
  default = 10
}

variable "admin_public_key" {
  type        = string
  default     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFOZQv8spJwsKhE202zjRHC/h/0m10n5m9B4Yg2jaGS7 nimbus@local"
  description = "A throwaway key; put your own here to log in with ssh -i. nimbus ssh needs none."
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-disk"
  location = "eastus"
}

resource "azurerm_virtual_network" "vnet" {
  name                = "vnet-disk"
  address_space       = ["10.61.0.0/16"]
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_subnet" "main" {
  name                 = "main"
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.vnet.name
  address_prefixes     = ["10.61.1.0/24"]
}

resource "azurerm_network_interface" "nic" {
  name                = "nic-disk"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  ip_configuration {
    name                          = "main"
    subnet_id                     = azurerm_subnet.main.id
    private_ip_address_allocation = "Dynamic"
  }
}

resource "azurerm_managed_disk" "data" {
  name                 = "data"
  location             = azurerm_resource_group.rg.location
  resource_group_name  = azurerm_resource_group.rg.name
  storage_account_type = "Standard_LRS"
  create_option        = "Empty"
  disk_size_gb         = var.data_gb
}

resource "azurerm_linux_virtual_machine" "vm" {
  name                  = "vm-disk"
  location              = azurerm_resource_group.rg.location
  resource_group_name   = azurerm_resource_group.rg.name
  size                  = "Standard_B1ms"
  admin_username        = "nimbus"
  network_interface_ids = [azurerm_network_interface.nic.id]

  admin_ssh_key {
    username   = "nimbus"
    public_key = var.admin_public_key
  }

  os_disk {
    caching              = "ReadWrite"
    storage_account_type = "Standard_LRS"
    disk_size_gb         = 40
  }

  source_image_reference {
    publisher = "Canonical"
    offer     = "ubuntu-24_04-lts"
    sku       = "server"
    version   = "latest"
  }

  # The disk comes a moment after the machine, so this waits for it. It makes a file
  # system only where there is none.
  custom_data = base64encode(<<-SH
    #!/bin/sh
    disk=/dev/disk/azure/scsi1/lun0
    until [ -b $disk ]; do sleep 1; done
    blkid $disk || mkfs.ext4 -q $disk
    mkdir -p /data
    echo "$disk /data ext4 defaults,nofail 0 2" >> /etc/fstab
    mount /data
    echo "begun on $(hostname) at $(date -u +%FT%TZ)" >> /data/begun
  SH
  )

  tags = { nimbus-vm = "true" }
}

resource "azurerm_virtual_machine_data_disk_attachment" "data" {
  managed_disk_id    = azurerm_managed_disk.data.id
  virtual_machine_id = azurerm_linux_virtual_machine.vm.id
  lun                = 0
  caching            = "ReadWrite"
}

output "look" {
  value = "nimbus ssh vm-disk -- cat /data/begun"
}
