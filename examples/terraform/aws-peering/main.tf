# Two networks, joined: a VPC peering, and public addresses beside it.
#
# `web` and `db` are in VPCs of their own. A peering that is accepted carries
# nothing yet: each side needs a route to the other. `db` lets in the members of
# `web`'s security group, which is a group of the other VPC:
#
#	terraform apply
#	nimbus ssh web -- wget -qO- -T 3 http://10.51.1.10:5432      # hello from db
#	nimbus ssh web -- wget -qO- -T 3 http://$(terraform output -raw db_public):81
#	                                                             # hello from db, over the internet
#	nimbus ssh web -- wget -qO- -T 3 http://10.51.1.10:81        # timed out: 81 is for web's public address
#
#	terraform apply -var way_back=false    # db has no route to web: no answer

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

variable "way_back" {
  type        = bool
  default     = true
  description = "Whether db's network has a route to web's."
}

locals {
  nets = { web = "10.50", db = "10.51" }
}

resource "aws_vpc" "net" {
  for_each   = local.nets
  cidr_block = "${each.value}.0.0/16"
  tags       = { Name = each.key }
}

resource "aws_subnet" "net" {
  for_each   = local.nets
  vpc_id     = aws_vpc.net[each.key].id
  cidr_block = "${each.value}.1.0/24"
  tags       = { Name = each.key }
}

resource "aws_internet_gateway" "net" {
  for_each = local.nets
  vpc_id   = aws_vpc.net[each.key].id
}

resource "aws_vpc_peering_connection" "web_db" {
  vpc_id      = aws_vpc.net["web"].id
  peer_vpc_id = aws_vpc.net["db"].id
  auto_accept = true
  tags        = { Name = "web-db" }
}

resource "aws_route_table" "net" {
  for_each = local.nets
  vpc_id   = aws_vpc.net[each.key].id
}

resource "aws_route_table_association" "net" {
  for_each       = local.nets
  subnet_id      = aws_subnet.net[each.key].id
  route_table_id = aws_route_table.net[each.key].id
}

resource "aws_route" "internet" {
  for_each               = local.nets
  route_table_id         = aws_route_table.net[each.key].id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.net[each.key].id
}

resource "aws_route" "to_db" {
  route_table_id            = aws_route_table.net["web"].id
  destination_cidr_block    = aws_vpc.net["db"].cidr_block
  vpc_peering_connection_id = aws_vpc_peering_connection.web_db.id
}

resource "aws_route" "to_web" {
  count                     = var.way_back ? 1 : 0
  route_table_id            = aws_route_table.net["db"].id
  destination_cidr_block    = aws_vpc.net["web"].cidr_block
  vpc_peering_connection_id = aws_vpc_peering_connection.web_db.id
}

resource "aws_security_group" "net" {
  for_each = local.nets
  name     = "peering-${each.key}"
  vpc_id   = aws_vpc.net[each.key].id
}

resource "aws_vpc_security_group_egress_rule" "out" {
  for_each          = local.nets
  security_group_id = aws_security_group.net[each.key].id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "-1"
}

resource "aws_vpc_security_group_ingress_rule" "from_web" {
  security_group_id            = aws_security_group.net["db"].id
  referenced_security_group_id = aws_security_group.net["web"].id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
  depends_on                   = [aws_vpc_peering_connection.web_db]
}

resource "aws_vpc_security_group_ingress_rule" "from_the_internet" {
  security_group_id = aws_security_group.net["db"].id
  cidr_ipv4         = "${aws_instance.vm["web"].public_ip}/32"
  ip_protocol       = "tcp"
  from_port         = 81
  to_port           = 81
}

resource "aws_instance" "vm" {
  for_each                    = local.nets
  ami                         = "ami-0nimbus"
  instance_type               = "t3.micro"
  subnet_id                   = aws_subnet.net[each.key].id
  private_ip                  = "${each.value}.1.10"
  associate_public_ip_address = true
  vpc_security_group_ids      = [aws_security_group.net[each.key].id]

  user_data = <<-EOT
    #!/bin/sh
    for port in 5432 81; do
      (while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello from ${each.key}' | nc -l -p $port >/dev/null; done) &
    done
  EOT

  tags = {
    Name           = each.key
    "nimbus:image" = "alpine:3.20"
  }

  depends_on = [aws_route.internet]
}

output "db_public" {
  value = aws_instance.vm["db"].public_ip
}
