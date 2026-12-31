# An EBS volume that outlives the instance it is on.
#
# The instance is a real virtual machine (the tag nimbus:vm), because a container
# has no block devices: to one of those a volume is attached in name only, and says
# so. `nimbus vm get ubuntu-24.04` downloads its system once.
#
#   terraform init && terraform apply
#   nimbus ssh db -- lsblk
#   nimbus ssh db -- cat /data/begun
#
# Then replace the instance and look again. What is on the volume is still there,
# and the script does not make another file system over it:
#
#   terraform apply -replace=aws_instance.db
#   nimbus ssh db -- cat /data/begun          # two lines
#
# Make it larger with -var data_gb=20: the machine sees the new size at once, and
# `resize2fs /dev/sdf` in it makes the file system as large, as on AWS.

terraform {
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
  description = "Nimbus's AWS port. One endpoint serves every service."
}

variable "data_gb" {
  type    = number
  default = 10
}

variable "ssh_public_key" {
  type        = string
  default     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKeyForNimbusLocalOnly nimbus@local"
  description = "Your public key, for ssh -i. nimbus ssh needs none."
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
    iam = var.nimbus_endpoint
  }
}

resource "aws_vpc" "main" {
  cidr_block = "10.60.0.0/16"
  tags       = { Name = "ebs" }
}

resource "aws_subnet" "main" {
  vpc_id            = aws_vpc.main.id
  cidr_block        = "10.60.1.0/24"
  availability_zone = "us-east-1a"
  tags              = { Name = "ebs" }
}

resource "aws_key_pair" "me" {
  key_name   = "ebs"
  public_key = var.ssh_public_key
}

# A volume is in one availability zone, and so must its instance be.
resource "aws_ebs_volume" "data" {
  availability_zone = aws_subnet.main.availability_zone
  size              = var.data_gb
  type              = "gp3"
  tags              = { Name = "data" }
}

resource "aws_instance" "db" {
  ami           = "ami-0123456789abcdef0"
  instance_type = "t3.small"
  subnet_id     = aws_subnet.main.id
  key_name      = aws_key_pair.me.key_name

  # The disk it starts from, which goes with it.
  root_block_device {
    volume_size = 20
    volume_type = "gp3"
  }

  # The volume comes a moment after the machine, so this waits for it. It makes a
  # file system only where there is none.
  user_data = <<-SH
    #!/bin/sh
    until [ -b /dev/sdf ]; do sleep 1; done
    blkid /dev/sdf || mkfs.ext4 -q /dev/sdf
    mkdir -p /data
    echo '/dev/sdf /data ext4 defaults,nofail 0 2' >> /etc/fstab
    mount /data
    echo "begun on $(hostname) at $(date -u +%FT%TZ)" >> /data/begun
  SH

  tags = {
    Name        = "db"
    "nimbus:vm" = "true"
  }
}

resource "aws_volume_attachment" "data" {
  device_name = "/dev/sdf"
  volume_id   = aws_ebs_volume.data.id
  instance_id = aws_instance.db.id
}

output "look" {
  value = "nimbus ssh db -- cat /data/begun"
}
