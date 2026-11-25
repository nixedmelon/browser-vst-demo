data "aws_ami" "gateway" {
  most_recent = true
  owners      = ["099720109477"] # Canonical

  filter {
    name   = "name"
    values = ["ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-arm64-server-*"]
  }
  filter {
    name   = "architecture"
    values = ["arm64"]
  }
  filter {
    name   = "virtualization-type"
    values = ["hvm"]
  }
}

locals {
  cloudflare_api_token_parameter = var.cloudflare_api_token_parameter != "" ? var.cloudflare_api_token_parameter : "/${var.name}/cloudflare-api-token"
  caddy_email_line               = var.gateway_acme_email != "" ? "email ${var.gateway_acme_email}" : ""
}

resource "aws_security_group" "gateway" {
  name_prefix = "${var.name}-gateway-"
  description = "Gateway HTTPS ingress"
  vpc_id      = local.gateway_vpc_id

  ingress {
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  ingress {
    from_port   = 443
    to_port     = 443
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port        = 0
    to_port          = 0
    protocol         = "-1"
    ipv6_cidr_blocks = ["::/0"]
  }

  tags = {
    Name = "${var.name}-gateway"
  }

  lifecycle {
    precondition {
      condition     = local.gateway_subnet_id != ""
      error_message = "Set gateway_subnet_id when create_network=false."
    }
  }
}

resource "aws_s3_bucket" "gateway_artifacts" {
  bucket_prefix = "${var.name}-gateway-"
  force_destroy = true

  tags = {
    Name = "${var.name}-gateway-artifacts"
  }
}

resource "aws_s3_bucket_public_access_block" "gateway_artifacts" {
  bucket = aws_s3_bucket.gateway_artifacts.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_object" "gateway_binary" {
  bucket       = aws_s3_bucket.gateway_artifacts.id
  key          = "gateway"
  source       = var.gateway_binary_path
  etag         = filemd5(var.gateway_binary_path)
  content_type = "application/octet-stream"
}

resource "aws_s3_object" "caddy_binary" {
  bucket       = aws_s3_bucket.gateway_artifacts.id
  key          = "caddy"
  source       = var.caddy_binary_path
  etag         = filemd5(var.caddy_binary_path)
  content_type = "application/octet-stream"
}

data "archive_file" "web_bundle" {
  type        = "tar.gz"
  source_dir  = "${path.module}/${var.web_bundle_dir}"
  output_path = "${path.module}/.web-build.tar.gz"
}

resource "aws_s3_object" "web_bundle" {
  bucket       = aws_s3_bucket.gateway_artifacts.id
  key          = "web-build.tar.gz"
  source       = data.archive_file.web_bundle.output_path
  etag         = data.archive_file.web_bundle.output_md5
  content_type = "application/gzip"
}

resource "aws_eip" "gateway" {
  domain = "vpc"

  tags = {
    Name = "${var.name}-gateway"
  }
}

resource "aws_instance" "gateway" {
  ami                         = var.gateway_ami_id != "" ? var.gateway_ami_id : data.aws_ami.gateway.id
  instance_type               = var.gateway_instance_type
  subnet_id                   = local.gateway_subnet_id
  vpc_security_group_ids      = [aws_security_group.gateway.id]
  iam_instance_profile        = aws_iam_instance_profile.gateway.name
  associate_public_ip_address = true

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_type           = "gp3"
    volume_size           = var.gateway_root_volume_size
    encrypted             = true
    delete_on_termination = true
  }

  user_data_replace_on_change = true

  user_data = base64encode(templatefile("${path.module}/gateway_user_data.sh.tftpl", {
    artifact_bucket                = aws_s3_bucket.gateway_artifacts.id
    aws_region                     = var.aws_region
    runtime_parameter              = aws_ssm_parameter.gateway_runtime.name
    worker_token_parameter         = var.worker_token_parameter
    cloudflare_api_token_parameter = local.cloudflare_api_token_parameter
    allowed_origins                = var.gateway_allowed_origins
    gateway_domain                 = var.gateway_domain
    caddy_email_line               = local.caddy_email_line
    gateway_sha256                 = filemd5(var.gateway_binary_path)
    caddy_sha256                   = filemd5(var.caddy_binary_path)
    web_bundle_sha256              = data.archive_file.web_bundle.output_base64sha256
    web_bundle_key                 = aws_s3_object.web_bundle.key
  }))

  tags = {
    Name = "${var.name}-gateway"
  }

  volume_tags = {
    Name = "${var.name}-gateway-root"
  }

  depends_on = [
    aws_iam_role_policy.gateway,
    aws_iam_role_policy_attachment.gateway_ssm,
    aws_s3_object.gateway_binary,
    aws_s3_object.caddy_binary,
    aws_s3_object.web_bundle,
  ]
}

resource "aws_eip_association" "gateway" {
  instance_id   = aws_instance.gateway.id
  allocation_id = aws_eip.gateway.id
}
