# A persistent disk that outlives the virtual machine it is on.
#
# The machine is a real one (the metadata nimbus-vm), because a container has no
# block devices: to one of those a disk is attached in name only, and says so.
# `nimbus vm get ubuntu-24.04` downloads its system once.
#
#   terraform init && terraform apply
#   nimbus ssh disk-vm -- lsblk
#   nimbus ssh disk-vm -- cat /data/begun
#
# Then replace the machine and look again. What is on the disk is still there, and
# the script does not make another file system over it:
#
#   terraform apply -replace=google_compute_instance.vm
#   nimbus ssh disk-vm -- cat /data/begun          # two lines
#
# Make it larger with -var data_gb=20: `resize2fs` in the machine then makes the
# file system as large, as on Google's.

terraform {
  required_version = ">= 1.5"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 6.0"
    }
  }
}

provider "google" {
  project      = "nimbus-local"
  region       = "us-central1"
  zone         = "us-central1-a"
  access_token = "nimbus"

  compute_custom_endpoint             = "${var.nimbus_endpoint}/compute/v1/"
  resource_manager_custom_endpoint    = "${var.nimbus_endpoint}/v1/"
  resource_manager_v3_custom_endpoint = "${var.nimbus_endpoint}/v3/"
}

variable "nimbus_endpoint" {
  type        = string
  default     = "http://localhost:4703"
  description = "Nimbus's GCP port."
}

variable "data_gb" {
  type    = number
  default = 10
}

resource "google_compute_network" "net" {
  name                    = "disk-net"
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "main" {
  name          = "disk-subnet"
  ip_cidr_range = "10.62.1.0/24"
  network       = google_compute_network.net.id
}

resource "google_compute_disk" "data" {
  name = "disk-data"
  type = "pd-balanced"
  size = var.data_gb
}

resource "google_compute_instance" "vm" {
  name         = "disk-vm"
  machine_type = "e2-small"

  boot_disk {
    initialize_params {
      image = "ubuntu-os-cloud/ubuntu-2404-lts-amd64"
      size  = 20
    }
  }

  # With the machine, at /dev/disk/by-id/google-data. Attached by a resource of its
  # own (google_compute_attached_disk) it would come a moment later.
  attached_disk {
    source      = google_compute_disk.data.id
    device_name = "data"
  }

  network_interface {
    subnetwork = google_compute_subnetwork.main.id
  }

  # Google runs this at every start. It makes a file system only where there is none.
  metadata = {
    nimbus-vm      = "true"
    startup-script = <<-SH
      #!/bin/sh
      disk=/dev/disk/by-id/google-data
      until [ -b $disk ]; do sleep 1; done
      blkid $disk || mkfs.ext4 -q $disk
      mkdir -p /data
      mountpoint -q /data || mount $disk /data
      echo "begun on $(hostname) at $(date -u +%FT%TZ)" >> /data/begun
    SH
  }

  # The provider asks for this wherever google_compute_attached_disk is used as well:
  # the instance reads back a disk that is not written here.
  lifecycle {
    ignore_changes = [attached_disk]
  }
}

resource "google_compute_disk" "extra" {
  name = "disk-extra"
  type = "pd-standard"
  size = 1
}

resource "google_compute_attached_disk" "extra" {
  disk        = google_compute_disk.extra.id
  instance    = google_compute_instance.vm.id
  device_name = "extra"
}

output "look" {
  value = "nimbus ssh disk-vm -- cat /data/begun"
}
