data "aws_ami" "worker" {
  count = var.ami_id == "" ? 1 : 0

  most_recent = true
  owners      = ["self"]

  filter {
    name   = "name"
    values = ["vst-browser-demo-worker-*"]
  }
  filter {
    name   = "state"
    values = ["available"]
  }
}

locals {
  worker_ami_id = var.ami_id != "" ? var.ami_id : try(data.aws_ami.worker[0].id, "")
}

resource "aws_launch_template" "worker" {
  name_prefix   = "${var.name}-worker-"
  image_id      = local.worker_ami_id
  instance_type = var.worker_instance_type
  key_name      = var.key_name != "" ? var.key_name : null

  iam_instance_profile {
    name = aws_iam_instance_profile.worker.name
  }

  vpc_security_group_ids = [aws_security_group.worker.id]

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  hibernation_options {
    configured = true
  }

  block_device_mappings {
    device_name = "/dev/sda1"
    ebs {
      volume_type           = "gp3"
      volume_size           = 100
      iops                  = 3000
      throughput            = 300
      encrypted             = true
      delete_on_termination = true
    }
  }

  user_data = base64encode(templatefile("${path.module}/user_data.sh.tftpl", {
    aws_region             = var.aws_region
    efs_id                 = aws_efs_file_system.plugins.id
    access_point_id        = aws_efs_access_point.worker.id
    gateway_url            = var.gateway_url
    worker_token_parameter = var.worker_token_parameter
    catalog_version        = var.catalog_version
    worker_version         = var.worker_version
  }))

  tag_specifications {
    resource_type = "instance"
    tags = {
      Name = "${var.name}-worker"
    }
  }

  tags = {
    Name = "${var.name}-worker"
  }
}

resource "aws_ssm_parameter" "gateway_runtime" {
  name = "/${var.name}/gateway-runtime"
  type = "String"
  value = jsonencode({
    launch_template_id      = aws_launch_template.worker.id
    launch_template_version = "$Latest"
    subnet_ids              = local.worker_subnet_ids
    instance_owner          = var.name
  })

  tags = {
    Name = "${var.name}-gateway-runtime"
  }
}
