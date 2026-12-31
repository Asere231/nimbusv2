# Who reaches whom: firewall rules between Compute instances.
#
# Nothing gets into an instance until a rule of its network says so. `db` answers
# on 5432 to instances with the tag `web`:
#
#	terraform apply
#	nimbus ssh web   -- wget -qO- -T 3 http://10.41.1.20:5432   # hello from db
#	nimbus ssh other -- wget -qO- -T 3 http://10.41.1.20:5432   # timed out
#
#	terraform apply -var open=true    # and a lower number wins: now `other` too
#
# Nimbus itself is reachable whatever the rules say, so metadata and the client
# libraries go on working.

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

variable "open" {
  type        = bool
  default     = false
  description = "Whether a rule of a higher priority opens the database to all."
}

resource "google_compute_network" "main" {
  name                    = "fw-net"
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "main" {
  name          = "fw-subnet"
  ip_cidr_range = "10.41.1.0/24"
  region        = "us-central1"
  network       = google_compute_network.main.id
}

resource "google_compute_firewall" "db_from_web" {
  name        = "db-from-web"
  network     = google_compute_network.main.name
  source_tags = ["web"]
  target_tags = ["db"]
  allow {
    protocol = "tcp"
    ports    = ["5432"]
  }
}

resource "google_compute_firewall" "db_closed" {
  name          = "db-closed"
  network       = google_compute_network.main.name
  priority      = 2000
  source_ranges = ["0.0.0.0/0"]
  target_tags   = ["db"]
  deny {
    protocol = "all"
  }
}

resource "google_compute_firewall" "db_open" {
  count         = var.open ? 1 : 0
  name          = "db-open"
  network       = google_compute_network.main.name
  priority      = 100
  source_ranges = ["10.41.0.0/16"]
  target_tags   = ["db"]
  allow {
    protocol = "tcp"
  }
}

resource "google_compute_instance" "vm" {
  for_each     = { web = "10.41.1.10", db = "10.41.1.20", other = "10.41.1.30" }
  name         = each.key
  machine_type = "e2-micro"
  tags         = [each.key]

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
    subnetwork = google_compute_subnetwork.main.id
    network_ip = each.value
  }
}

output "addresses" {
  value = { for name, vm in google_compute_instance.vm : name => vm.network_interface[0].network_ip }
}
