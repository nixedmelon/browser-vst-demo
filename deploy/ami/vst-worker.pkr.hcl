packer {
  required_plugins {
    amazon = {
      source  = "github.com/hashicorp/amazon"
      version = ">= 1.2.8"
    }
  }
}

variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "subnet_id" {
  type        = string
  description = "Subnet used only while building the AMI"
}

variable "source_ami" {
  type        = string
  default     = ""
  description = "Optional Ubuntu 22.04 AMI override"
}

variable "instance_type" {
  type    = string
  default = "c5.2xlarge"
}

variable "efs_id" {
  type        = string
  default     = ""
  description = "Optional EFS file system whose plugin images are preloaded into the AMI"
}

variable "worker_security_group_id" {
  type        = string
  default     = ""
  description = "Worker security group allowed to mount EFS during the build"
}

data "amazon-ami" "ubuntu" {
  filters = {
    // Ubuntu 22.04.2 LTS is on EC2's supported hibernation AMI list.
    name                = "ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-*"
    root-device-type    = "ebs"
    virtualization-type = "hvm"
  }
  owners      = ["099720109477"]
  most_recent = true
  region      = var.aws_region
}

source "amazon-ebs" "worker" {
  region        = var.aws_region
  instance_type = var.instance_type
  ssh_username  = "ubuntu"
  ami_name      = "vst-browser-demo-worker-{{timestamp}}"
  subnet_id     = var.subnet_id
  source_ami    = var.source_ami != "" ? var.source_ami : data.amazon-ami.ubuntu.id

  # Plugin collections need the larger root volume to live in the image.
  security_group_ids = var.worker_security_group_id != "" ? [var.worker_security_group_id] : []

  launch_block_device_mappings {
    device_name           = "/dev/sda1"
    volume_size           = 50
    volume_type           = "gp3"
    delete_on_termination = true
  }

  tags = {
    Name = "vst-browser-demo-worker"
  }
}

build {
  sources = ["source.amazon-ebs.worker"]

  provisioner "shell" {
    inline = [
      "mkdir -p /tmp/vst-install/runtime",
      "echo EFS_ID=${var.efs_id} > /tmp/vst-install/build.env",
      "echo AWS_REGION=${var.aws_region} >> /tmp/vst-install/build.env",
    ]
  }

  provisioner "file" {
    source      = "bin/engine"
    destination = "/tmp/vst-install/engine"
  }

  provisioner "file" {
    source      = "bin/worker"
    destination = "/tmp/vst-install/worker"
  }

  provisioner "file" {
    source      = "deploy/systemd/vst-worker.service"
    destination = "/tmp/vst-install/vst-worker.service"
  }

  provisioner "file" {
    source      = "deploy/ami/vst-worker.env.example"
    destination = "/tmp/vst-install/vst-worker.env.example"
  }

  provisioner "file" {
    source      = "deploy/ami/provision.sh"
    destination = "/tmp/vst-install/provision.sh"
  }

  provisioner "shell" {
    execute_command = "chmod +x {{ .Path }}; sudo {{ .Path }}"
    script          = "deploy/ami/provision.sh"
    timeout         = "30m"
  }
}
