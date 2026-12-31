# Two AWS accounts in one organization.
#
#   nimbus start --clouds aws --enforce-iam     (in another terminal)
#   terraform init && terraform apply
#
# Terraform makes the second account and works in it, by assuming the role that
# every new account comes with. Then try what each side may do:
#
#   # A role of the first account reads the second one's bucket. Its own policy
#   # allows it and so does the bucket's, and both have to.
#   AWS_ACCESS_KEY_ID=reader aws --endpoint-url http://localhost:4702 \
#     s3 cp s3://dev-shared/k -
#
#   # The second account's root may not make a network: a service control policy
#   # on the unit it is in says so.
#   AWS_ACCESS_KEY_ID=$(terraform output -raw dev) \
#     aws --endpoint-url http://localhost:4702 ec2 create-vpc --cidr-block 10.0.0.0/16

terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 5.0" }
  }
}
locals {
  ep = "http://localhost:4702"
}
provider "aws" {
  region                  = "us-east-1"
  access_key              = "nimbus"
  secret_key              = "nimbus"
  s3_use_path_style       = true
  skip_metadata_api_check = true
  endpoints {
    organizations = local.ep
    sts           = local.ep
    iam           = local.ep
    s3            = local.ep
    sqs           = local.ep
    ec2           = local.ep
  }
}
provider "aws" {
  alias                   = "dev"
  region                  = "us-east-1"
  access_key              = "nimbus"
  secret_key              = "nimbus"
  s3_use_path_style       = true
  skip_metadata_api_check = true
  assume_role {
    role_arn = "arn:aws:iam::${aws_organizations_account.dev.id}:role/OrganizationAccountAccessRole"
  }
  endpoints {
    organizations = local.ep
    sts           = local.ep
    iam           = local.ep
    s3            = local.ep
    sqs           = local.ep
    ec2           = local.ep
  }
}
resource "aws_organizations_organization" "o" {
  feature_set                   = "ALL"
  enabled_policy_types          = ["SERVICE_CONTROL_POLICY"]
  aws_service_access_principals = ["sso.amazonaws.com"]
}
resource "aws_organizations_organizational_unit" "work" {
  name      = "work"
  parent_id = aws_organizations_organization.o.roots[0].id
  tags      = { team = "a" }
}
resource "aws_organizations_account" "dev" {
  name              = "dev"
  email             = "dev@example.com"
  parent_id         = aws_organizations_organizational_unit.work.id
  close_on_deletion = true
  tags              = { env = "dev" }
}
resource "aws_organizations_policy" "novpc" {
  name       = "no networks"
  depends_on = [aws_organizations_organization.o]
  content    = jsonencode({ Version = "2012-10-17", Statement = [{ Effect = "Deny", Action = "ec2:CreateVpc", Resource = "*" }] })
}
resource "aws_organizations_policy_attachment" "novpc" {
  policy_id = aws_organizations_policy.novpc.id
  target_id = aws_organizations_organizational_unit.work.id
}
resource "aws_iam_role" "reader" {
  name               = "reader"
  assume_role_policy = jsonencode({ Version = "2012-10-17", Statement = [{ Effect = "Allow", Principal = { AWS = "000000000000" }, Action = "sts:AssumeRole" }] })
}
resource "aws_iam_role_policy" "reader" {
  role   = aws_iam_role.reader.name
  policy = jsonencode({ Version = "2012-10-17", Statement = [{ Effect = "Allow", Action = ["s3:GetObject", "sqs:*"], Resource = "*" }] })
}
resource "aws_s3_bucket" "shared" {
  provider      = aws.dev
  bucket        = "dev-shared"
  force_destroy = true
}
resource "aws_s3_object" "k" {
  provider = aws.dev
  bucket   = aws_s3_bucket.shared.id
  key      = "k"
  content  = "from dev"
}
resource "aws_s3_bucket_policy" "shared" {
  provider = aws.dev
  bucket   = aws_s3_bucket.shared.id
  policy = jsonencode({ Version = "2012-10-17", Statement = [{ Effect = "Allow", Principal = "*", Action = "s3:GetObject", Resource = "${aws_s3_bucket.shared.arn}/*",
  Condition = { StringEquals = { "aws:PrincipalOrgID" = aws_organizations_organization.o.id } } }] })
}
resource "aws_sqs_queue" "q" {
  provider = aws.dev
  name     = "orders"
}
output "dev" { value = aws_organizations_account.dev.id }
output "queue" { value = aws_sqs_queue.q.url }
