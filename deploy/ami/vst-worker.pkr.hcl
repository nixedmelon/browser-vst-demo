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

  tags = {
    Name = "vst-browser-demo-worker"
  }
}

build {
  sources = ["source.amazon-ebs.worker"]

  provisioner "shell" {
    inline = [
      "mkdir -p /tmp/vst-install/runtime",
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
    source      = "deploy/artifacts/host-image.tar"
    destination = "/tmp/vst-install/host-image.tar"
  }

  provisioner "file" {
    source      = "deploy/artifacts/runtime"
    destination = "/tmp/vst-install/runtime"
  }

  provisioner "file" {
    source      = "deploy/ami/provision.sh"
    destination = "/tmp/vst-install/provision.sh"
  }

  provisioner "shell" {
    execute_command = "chmod +x {{ .Path }}; sudo {{ .Path }}"
    script          = "deploy/ami/provision.sh"
  }
}
