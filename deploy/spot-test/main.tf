data "aws_caller_identity" "current" {}

data "aws_ami" "ubuntu" {
  most_recent = true
  owners      = ["099720109477"]

  filter {
    name   = "name"
    values = ["ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-*"]
  }
  filter {
    name   = "architecture"
    values = ["x86_64"]
  }
  filter {
    name   = "virtualization-type"
    values = ["hvm"]
  }
}

data "aws_subnet" "selected" {
  count = var.subnet_id == "" ? 0 : 1
  id    = var.subnet_id
}

locals {
  subnet_id = var.subnet_id != "" ? var.subnet_id : one(aws_subnet.test[*].id)
  vpc_id    = var.subnet_id != "" ? data.aws_subnet.selected[0].vpc_id : one(aws_vpc.test[*].id)
}

resource "aws_vpc" "test" {
  count = var.subnet_id == "" ? 1 : 0

  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = {
    Name = "vst-spot-test"
  }
}

resource "aws_subnet" "test" {
  count = var.subnet_id == "" ? 1 : 0

  vpc_id                  = one(aws_vpc.test[*].id)
  cidr_block              = var.subnet_cidr
  availability_zone       = var.availability_zone != "" ? var.availability_zone : null
  map_public_ip_on_launch = var.associate_public_ip

  tags = {
    Name = "vst-spot-test"
  }
}

resource "aws_internet_gateway" "test" {
  count = var.subnet_id == "" ? 1 : 0

  vpc_id = one(aws_vpc.test[*].id)

  tags = {
    Name = "vst-spot-test"
  }
}

resource "aws_route_table" "test" {
  count = var.subnet_id == "" ? 1 : 0

  vpc_id = one(aws_vpc.test[*].id)

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = one(aws_internet_gateway.test[*].id)
  }

  tags = {
    Name = "vst-spot-test"
  }
}

resource "aws_route_table_association" "test" {
  count = var.subnet_id == "" ? 1 : 0

  subnet_id      = one(aws_subnet.test[*].id)
  route_table_id = one(aws_route_table.test[*].id)
}

resource "aws_s3_bucket" "artifacts" {
  bucket_prefix = var.bucket_prefix
  force_destroy = true

  tags = {
    Name = "vst-spot-test-artifacts"
  }
}

resource "aws_s3_bucket_public_access_block" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_object" "engine" {
  bucket       = aws_s3_bucket.artifacts.id
  key          = "engine"
  source       = var.engine_path
  source_hash  = filemd5(var.engine_path)
  content_type = "application/octet-stream"

}

resource "aws_s3_object" "worker" {
  bucket       = aws_s3_bucket.artifacts.id
  key          = "worker"
  source       = var.worker_path
  source_hash  = filemd5(var.worker_path)
  content_type = "application/octet-stream"

}

resource "aws_s3_object" "host_image" {
  bucket       = aws_s3_bucket.artifacts.id
  key          = "host.tar"
  source       = var.host_image_path
  source_hash  = filemd5(var.host_image_path)
  content_type = "application/octet-stream"

}

resource "aws_s3_object" "plugin_image" {
  bucket       = aws_s3_bucket.artifacts.id
  key          = "plugin.tar"
  source       = var.plugin_image_path
  source_hash  = filemd5(var.plugin_image_path)
  content_type = "application/octet-stream"

}

resource "aws_security_group" "worker" {
  name_prefix = "vst-spot-test-"
  description = "Spot test worker egress only"
  vpc_id      = local.vpc_id

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = {
    Name = "vst-spot-test-worker"
  }
}

data "aws_iam_policy_document" "assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "worker" {
  name_prefix        = "vst-spot-test-"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "artifacts" {
  statement {
    actions   = ["s3:GetObject"]
    resources = ["${aws_s3_bucket.artifacts.arn}/*"]
  }
}

resource "aws_iam_role_policy" "artifacts" {
  name   = "artifacts"
  role   = aws_iam_role.worker.id
  policy = data.aws_iam_policy_document.artifacts.json
}

resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.worker.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "worker" {
  name_prefix = "vst-spot-test-"
  role        = aws_iam_role.worker.name
}

resource "aws_instance" "worker" {
  ami                         = var.ami_id != "" ? var.ami_id : data.aws_ami.ubuntu.id
  instance_type               = var.instance_type
  subnet_id                   = local.subnet_id
  vpc_security_group_ids      = [aws_security_group.worker.id]
  iam_instance_profile        = aws_iam_instance_profile.worker.name
  associate_public_ip_address = var.associate_public_ip
  key_name                    = var.key_name != "" ? var.key_name : null

  instance_market_options {
    market_type = "spot"
    spot_options {
      spot_instance_type             = "one-time"
      instance_interruption_behavior = "terminate"
    }
  }

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_type           = "gp3"
    volume_size           = var.root_volume_size
    iops                  = 3000
    throughput            = 300
    encrypted             = true
    delete_on_termination = true
  }

  user_data_replace_on_change = true

  user_data = base64encode(templatefile("${path.module}/user_data.sh.tftpl", {
    aws_region     = var.aws_region
    bucket         = aws_s3_bucket.artifacts.id
    gateway_url    = var.gateway_url
    worker_token   = var.worker_token
    worker_version = var.worker_version
  }))

  tags = {
    Name = "vst-spot-test-worker"
  }

  depends_on = [
    aws_s3_object.engine,
    aws_s3_object.worker,
    aws_s3_object.host_image,
    aws_s3_object.plugin_image,
    aws_s3_bucket_public_access_block.artifacts,
    aws_iam_role_policy.artifacts,
    aws_iam_role_policy_attachment.ssm,
    aws_route_table_association.test,
  ]
}

output "instance_id" {
  value = aws_instance.worker.id
}

output "public_ip" {
  value = aws_instance.worker.public_ip
}

output "gateway_url" {
  value = var.gateway_url
}

output "artifact_bucket" {
  value = aws_s3_bucket.artifacts.id
}

output "vpc_id" {
  value = local.vpc_id
}

output "subnet_id" {
  value = local.subnet_id
}
