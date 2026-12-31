# Which instances reach the internet: the usual public and private subnets.
#
# An instance reaches it through its subnet's route table: by an internet
# gateway if it has a public address of its own, or by a NAT gateway, which
# itself stands in the public subnet.
#
#	terraform apply                      # both reach the internet
#	terraform apply -var nat=false       # `private` no longer does
#	nimbus ssh private -- wget -qO- -T 5 http://example.com
#
# With nat = false the command fails at once with "Network unreachable", as the
# name still resolves. Nimbus itself is always reachable, so metadata and the
# client libraries go on working; on AWS they would need a VPC endpoint.

terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "nimbus"
  secret_key                  = "nimbus"
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true

  endpoints {
    ec2 = var.nimbus_endpoint
    iam = var.nimbus_endpoint
    sts = var.nimbus_endpoint
  }
}

variable "nimbus_endpoint" {
  type        = string
  default     = "http://localhost:4702"
  description = "Nimbus's AWS port. One endpoint serves every API."
}

variable "nat" {
  type        = bool
  default     = true
  description = "Whether the private subnet has a NAT gateway."
}

resource "aws_vpc" "main" {
  cidr_block = "10.40.0.0/16"
  tags       = { Name = "nat-vpc" }
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = "nat-igw" }
}

resource "aws_subnet" "public" {
  vpc_id                  = aws_vpc.main.id
  cidr_block              = "10.40.1.0/24"
  map_public_ip_on_launch = true
  tags                    = { Name = "public" }
}

resource "aws_subnet" "private" {
  vpc_id     = aws_vpc.main.id
  cidr_block = "10.40.2.0/24"
  tags       = { Name = "private" }
}

resource "aws_eip" "nat" {
  count  = var.nat ? 1 : 0
  domain = "vpc"
}

resource "aws_nat_gateway" "main" {
  count         = var.nat ? 1 : 0
  allocation_id = aws_eip.nat[0].id
  subnet_id     = aws_subnet.public.id
  depends_on    = [aws_internet_gateway.main]
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = "public-rt" }
}

resource "aws_route" "public" {
  route_table_id         = aws_route_table.public.id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.main.id
}

resource "aws_route_table" "private" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = "private-rt" }
}

resource "aws_route" "private" {
  count                  = var.nat ? 1 : 0
  route_table_id         = aws_route_table.private.id
  destination_cidr_block = "0.0.0.0/0"
  nat_gateway_id         = aws_nat_gateway.main[0].id
}

resource "aws_route_table_association" "public" {
  subnet_id      = aws_subnet.public.id
  route_table_id = aws_route_table.public.id
}

resource "aws_route_table_association" "private" {
  subnet_id      = aws_subnet.private.id
  route_table_id = aws_route_table.private.id
}

resource "aws_instance" "vm" {
  for_each      = { public = aws_subnet.public.id, private = aws_subnet.private.id }
  ami           = "ami-0abcdef1234567890"
  instance_type = "t3.micro"
  subnet_id     = each.value

  tags = { Name = each.key }
}

output "public_addresses" {
  value = { for name, vm in aws_instance.vm : name => vm.public_ip }
}
