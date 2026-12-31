# Which instances reach the internet, and Cloud NAT.
#
# An instance with no external address reaches nothing outside its network
# until a Cloud NAT serves its subnet. Two instances here say which is which:
#
#	terraform apply                      # both reach the internet
#	terraform apply -var nat=false       # `private` no longer does
#	nimbus ssh private -- wget -qO- -T 5 http://example.com
#
# With nat = false the command fails at once with "Network unreachable", as the
# name still resolves. Nimbus itself is always reachable, so metadata and the
# client libraries go on working; on Google they would need Private Google
# Access.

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
  project                 = "nimbus-local"
  region                  = "us-central1"
  zone                    = "us-central1-a"
  access_token            = "nimbus"
  compute_custom_endpoint = "${var.nimbus_endpoint}/compute/v1/"
}

variable "nimbus_endpoint" {
  type        = string
  default     = "http://localhost:4703"
  description = "Nimbus's GCP port. One endpoint serves every API."
}

variable "nat" {
  type        = bool
  default     = true
  description = "Whether the private subnet has a Cloud NAT."
}

resource "google_compute_network" "vpc" {
  name                    = "nat-net"
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "private" {
  name          = "nat-private"
  ip_cidr_range = "10.30.0.0/24"
  region        = "us-central1"
  network       = google_compute_network.vpc.id
}

resource "google_compute_router" "router" {
  name    = "nat-router"
  region  = "us-central1"
  network = google_compute_network.vpc.id
}

# Reserved addresses: one for the NAT, one for the public instance and one inside
# the subnet for the private one. A reserved address is in use while something
# has it, and is not deleted under it.
resource "google_compute_address" "external" {
  for_each = toset(["nat", "public"])
  name     = "nat-${each.key}-ip"
  region   = "us-central1"
  labels   = { role = each.key }
}

resource "google_compute_address" "inside" {
  name         = "nat-inside-ip"
  region       = "us-central1"
  address_type = "INTERNAL"
  subnetwork   = google_compute_subnetwork.private.id
  address      = "10.30.0.20"
}

resource "google_compute_router_nat" "nat" {
  count                              = var.nat ? 1 : 0
  name                               = "nat"
  router                             = google_compute_router.router.name
  region                             = google_compute_router.router.region
  nat_ip_allocate_option             = "MANUAL_ONLY"
  nat_ips                            = [google_compute_address.external["nat"].self_link]
  source_subnetwork_ip_ranges_to_nat = "LIST_OF_SUBNETWORKS"

  subnetwork {
    name                    = google_compute_subnetwork.private.id
    source_ip_ranges_to_nat = ["ALL_IP_RANGES"]
  }
}

resource "google_compute_instance" "vm" {
  for_each     = toset(["private", "public"])
  name         = each.key
  machine_type = "e2-micro"

  boot_disk {
    initialize_params {
      image = "debian-cloud/debian-12"
    }
  }

  # A small image with wget in it, where debian:12 has none.
  metadata = {
    nimbus-image = "alpine:3.20"
  }

  network_interface {
    subnetwork = google_compute_subnetwork.private.id
    network_ip = each.key == "private" ? google_compute_address.inside.address : null

    # An empty block would ask for any external address.
    dynamic "access_config" {
      for_each = each.key == "public" ? [1] : []
      content {
        nat_ip = google_compute_address.external["public"].address
      }
    }
  }
}

output "external_addresses" {
  value = { for name, vm in google_compute_instance.vm : name => try(vm.network_interface[0].access_config[0].nat_ip, "none") }
}
