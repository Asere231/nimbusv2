# Who reaches whom: security groups between instances.
#
# Three instances in one subnet reach each other at their private addresses, and
# only where a security group lets them. `db` answers on 5432 to the members of
# `web`'s group and to nobody else, and has no way out:
#
#	terraform apply
#	nimbus ssh web   -- wget -qO- -T 3 http://10.40.1.20:5432   # hello from db
#	nimbus ssh other -- wget -qO- -T 3 http://10.40.1.20:5432   # timed out
#	nimbus ssh web   -- wget -qO- -T 3 http://10.40.1.20:81     # timed out
#
# A function in the VPC is a member of a group like an instance. `ask` is in
# `web`'s, and answers what the database says and that it has no way out:
#
#	aws lambda invoke --function-name ask out.json && cat out.json
#
# Nimbus itself is reachable whatever the rules say, so metadata and the AWS
# SDKs go on working.

terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
    archive = {
      source  = "hashicorp/archive"
      version = "~> 2.4"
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
    ec2    = var.nimbus_endpoint
    sts    = var.nimbus_endpoint
    iam    = var.nimbus_endpoint
    lambda = var.nimbus_endpoint
  }
}

resource "aws_vpc" "main" {
  cidr_block = "10.40.0.0/16"
}

resource "aws_subnet" "main" {
  vpc_id     = aws_vpc.main.id
  cidr_block = "10.40.1.0/24"
}

# Each rule is a resource of its own, the way AWS recommends.
resource "aws_security_group" "tier" {
  for_each    = toset(["web", "db", "other"])
  name        = "tier-${each.key}"
  description = "The ${each.key} tier"
  vpc_id      = aws_vpc.main.id
}

resource "aws_vpc_security_group_ingress_rule" "db_from_web" {
  security_group_id            = aws_security_group.tier["db"].id
  referenced_security_group_id = aws_security_group.tier["web"].id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
  tags                         = { Name = "db-from-web" }
}

# Terraform takes away the rule that lets everything out, so it is given back
# to the two that need it.
resource "aws_vpc_security_group_egress_rule" "out" {
  for_each          = toset(["web", "other"])
  security_group_id = aws_security_group.tier[each.key].id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "-1"
}

resource "aws_instance" "vm" {
  for_each               = { web = "10.40.1.10", db = "10.40.1.20", other = "10.40.1.30" }
  ami                    = "ami-0nimbus"
  instance_type          = "t3.micro"
  subnet_id              = aws_subnet.main.id
  private_ip             = each.value
  vpc_security_group_ids = [aws_security_group.tier[each.key].id]

  # Two ports that answer, so that what a rule leaves out can be seen.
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
}

data "archive_file" "ask" {
  type        = "zip"
  output_path = "${path.module}/ask.zip"
  source {
    filename = "app.py"
    content  = <<-EOT
      import urllib.request


      def get(url):
          try:
              return urllib.request.urlopen(url, timeout=3).read().decode()
          except OSError as e:
              return f"no answer: {e}"


      def handler(event, context):
          return {"db": get("http://10.40.1.20:5432"), "internet": get("http://1.1.1.1")}
    EOT
  }
}

resource "aws_iam_role" "ask" {
  name = "ask"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "lambda.amazonaws.com" }
    }]
  })
}

resource "aws_lambda_function" "ask" {
  function_name    = "ask"
  role             = aws_iam_role.ask.arn
  runtime          = "python3.12"
  handler          = "app.handler"
  timeout          = 20
  filename         = data.archive_file.ask.output_path
  source_code_hash = data.archive_file.ask.output_base64sha256

  vpc_config {
    subnet_ids         = [aws_subnet.main.id]
    security_group_ids = [aws_security_group.tier["web"].id]
  }
}

output "addresses" {
  value = { for name, vm in aws_instance.vm : name => vm.private_ip }
}
