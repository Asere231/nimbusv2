# A site-to-site VPN: a VPC, and an office behind a router of its own.
#
# AWS's ends of the two tunnels run with strongSwan. The office is simulated by a
# command, which is set up with the configuration that AWS gives for the router, and
# has one computer behind it at 192.168.50.10:
#
#	nimbus vpn get                                     # once: strongSwan, 13 MB
#	terraform apply
#	nimbus vpn connect $(terraform output -raw vpn)
#	nimbus ssh db -- wget -qO- -T 3 http://192.168.50.10    # hello from 192.168.50.10
#	docker exec $(docker ps -qf name=nimbus-vpn-device) \
#	  wget -qO- -T 3 http://10.60.1.10:5432                 # hello from db
#	docker exec $(docker ps -qf name=nimbus-vpn-device) \
#	  wget -qO- -T 3 http://10.60.1.10:81                   # timed out: the group lets in 5432
#	nimbus vpn disconnect $(terraform output -raw vpn)      # and nobody reaches anybody
#
#	terraform apply -var bgp=true       # the router says by BGP what is behind it

terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

variable "nimbus_endpoint" {
  type        = string
  default     = "http://localhost:4702"
  description = "Nimbus's AWS port."
}

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "nimbus"
  secret_key                  = "nimbus"
  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_requesting_account_id  = true

  endpoints {
    ec2 = var.nimbus_endpoint
    sts = var.nimbus_endpoint
  }
}

variable "bgp" {
  type        = bool
  default     = false
  description = "Whether the office's range is announced by BGP. Otherwise it is a static route."
}

locals {
  office = "192.168.50.0/24"
}

resource "aws_vpc" "net" {
  cidr_block = "10.60.0.0/16"
  tags       = { Name = "vpn" }
}

resource "aws_subnet" "app" {
  vpc_id     = aws_vpc.net.id
  cidr_block = "10.60.1.0/24"
  tags       = { Name = "app" }
}

resource "aws_vpn_gateway" "vgw" {
  vpc_id = aws_vpc.net.id
  tags   = { Name = "vpn" }
}

# The office's router, by its address on the internet.
resource "aws_customer_gateway" "office" {
  type       = "ipsec.1"
  ip_address = "203.0.113.5"
  bgp_asn    = 65010
  tags       = { Name = "office" }
}

resource "aws_vpn_connection" "office" {
  type                = "ipsec.1"
  vpn_gateway_id      = aws_vpn_gateway.vgw.id
  customer_gateway_id = aws_customer_gateway.office.id
  static_routes_only  = !var.bgp
  tags                = { Name = "office" }
}

resource "aws_vpn_connection_route" "office" {
  count                  = var.bgp ? 0 : 1
  vpn_connection_id      = aws_vpn_connection.office.id
  destination_cidr_block = local.office
}

# The way there is in the table for as long as a tunnel is up.
resource "aws_route_table" "app" {
  vpc_id = aws_vpc.net.id
}

resource "aws_route_table_association" "app" {
  subnet_id      = aws_subnet.app.id
  route_table_id = aws_route_table.app.id
}

resource "aws_vpn_gateway_route_propagation" "app" {
  vpn_gateway_id = aws_vpn_gateway.vgw.id
  route_table_id = aws_route_table.app.id
}

resource "aws_security_group" "db" {
  name   = "db"
  vpc_id = aws_vpc.net.id

  ingress {
    description = "the office"
    from_port   = 5432
    to_port     = 5432
    protocol    = "tcp"
    cidr_blocks = [local.office]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_instance" "db" {
  ami                    = "ami-0nimbus"
  instance_type          = "t3.micro"
  subnet_id              = aws_subnet.app.id
  private_ip             = "10.60.1.10"
  vpc_security_group_ids = [aws_security_group.db.id]

  tags = {
    Name           = "db"
    "nimbus:image" = "alpine:3.20"
  }

  user_data = <<-EOT
    #!/bin/sh
    serve() { while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello from db' | nc -l -p $1 >/dev/null; done; }
    serve 81 &
    serve 5432 &
  EOT
}

output "vpn" {
  value = aws_vpn_connection.office.id
}
