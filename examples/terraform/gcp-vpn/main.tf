# Three networks, joined two ways: a VPC peering and an HA VPN.
#
# `web` is in a network of its own. `db`'s is peered with it, and `office`'s is
# at the other end of a VPN between two Cloud Routers. Firewall rules let the
# ranges in, as a network tag means nothing in another network:
#
#	terraform apply
#	nimbus ssh web    -- wget -qO- -T 3 http://10.61.1.10:5432   # hello from db, over the peering
#	nimbus ssh web    -- wget -qO- -T 3 http://10.62.1.10:5432   # hello from office, over the VPN
#	nimbus ssh office -- wget -qO- -T 3 http://10.61.1.10:5432   # no answer: neither carries further
#	gcloud compute vpn-tunnels describe web --region us-central1 # ESTABLISHED
#
#	terraform apply -var secret=another   # one side has it wrong: no answer from office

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


variable "secret" {
  type        = string
  default     = "one-secret-for-both"
  description = "The shared secret as `office` has it."
}

locals {
  nets = { web = "10.60", db = "10.61", office = "10.62" }
  ends = {
    web    = { asn = 64514, other = "office", ip = "169.254.0.1", peer = "169.254.0.2", peer_asn = 64515, secret = "one-secret-for-both" }
    office = { asn = 64515, other = "web", ip = "169.254.0.2", peer = "169.254.0.1", peer_asn = 64514, secret = var.secret }
  }
}

resource "google_compute_network" "net" {
  for_each                = local.nets
  name                    = each.key
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "net" {
  for_each      = local.nets
  name          = each.key
  ip_cidr_range = "${each.value}.1.0/24"
  region        = "us-central1"
  network       = google_compute_network.net[each.key].id
}

resource "google_compute_firewall" "inside" {
  for_each      = local.nets
  name          = "inside-${each.key}"
  network       = google_compute_network.net[each.key].name
  source_ranges = ["10.0.0.0/8"]
  allow {
    protocol = "tcp"
    ports    = ["5432"]
  }
}

resource "google_compute_network_peering" "web_db" {
  name         = "web-db"
  network      = google_compute_network.net["web"].self_link
  peer_network = google_compute_network.net["db"].self_link
}

resource "google_compute_network_peering" "db_web" {
  name         = "db-web"
  network      = google_compute_network.net["db"].self_link
  peer_network = google_compute_network.net["web"].self_link
}

resource "google_compute_ha_vpn_gateway" "end" {
  for_each = local.ends
  name     = each.key
  region   = "us-central1"
  network  = google_compute_network.net[each.key].id
}

resource "google_compute_router" "end" {
  for_each = local.ends
  name     = each.key
  region   = "us-central1"
  network  = google_compute_network.net[each.key].name
  bgp {
    asn = each.value.asn
  }
}

resource "google_compute_vpn_tunnel" "end" {
  for_each              = local.ends
  name                  = each.key
  region                = "us-central1"
  vpn_gateway           = google_compute_ha_vpn_gateway.end[each.key].id
  vpn_gateway_interface = 0
  peer_gcp_gateway      = google_compute_ha_vpn_gateway.end[each.value.other].id
  shared_secret         = each.value.secret
  router                = google_compute_router.end[each.key].id
}

resource "google_compute_router_interface" "end" {
  for_each   = local.ends
  name       = "to-${each.value.other}"
  router     = google_compute_router.end[each.key].name
  region     = "us-central1"
  ip_range   = "${each.value.ip}/30"
  vpn_tunnel = google_compute_vpn_tunnel.end[each.key].name
}

resource "google_compute_router_peer" "end" {
  for_each        = local.ends
  name            = "to-${each.value.other}"
  router          = google_compute_router.end[each.key].name
  region          = "us-central1"
  interface       = google_compute_router_interface.end[each.key].name
  peer_ip_address = each.value.peer
  peer_asn        = each.value.peer_asn
}

resource "google_compute_instance" "vm" {
  for_each     = local.nets
  name         = each.key
  machine_type = "e2-micro"
  zone         = "us-central1-a"

  boot_disk {
    initialize_params {
      image = "debian-cloud/debian-12"
    }
  }

  metadata = {
    nimbus-image = "alpine:3.20"
  }

  metadata_startup_script = <<-EOT
    #!/bin/sh
    (while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello from ${each.key}' | nc -l -p 5432 >/dev/null; done) &
  EOT

  network_interface {
    subnetwork = google_compute_subnetwork.net[each.key].id
    network_ip = "${each.value}.1.10"
  }
}
