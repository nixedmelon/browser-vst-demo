data "aws_availability_zones" "available" {
  state = "available"
}

data "aws_subnet" "existing_worker" {
  count = var.create_network || length(var.subnet_ids) == 0 ? 0 : 1
  id    = var.subnet_ids[0]
}

data "aws_subnet" "existing_gateway" {
  count = var.create_network || var.gateway_subnet_id == "" ? 0 : 1
  id    = var.gateway_subnet_id
}

locals {
  worker_subnet_ids = var.create_network ? aws_subnet.public[*].id : var.subnet_ids
  gateway_subnet_id = var.create_network ? try(aws_subnet.public[0].id, "") : var.gateway_subnet_id
  worker_vpc_id     = var.create_network ? try(aws_vpc.this[0].id, "") : try(data.aws_subnet.existing_worker[0].vpc_id, "")
  gateway_vpc_id    = var.create_network ? try(aws_vpc.this[0].id, "") : try(data.aws_subnet.existing_gateway[0].vpc_id, "")
}

resource "aws_vpc" "this" {
  count = var.create_network ? 1 : 0

  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = {
    Name = "${var.name}-vpc"
  }
}

resource "aws_internet_gateway" "this" {
  count = var.create_network ? 1 : 0

  vpc_id = aws_vpc.this[0].id

  tags = {
    Name = "${var.name}-igw"
  }
}

resource "aws_subnet" "public" {
  count = var.create_network ? length(var.public_subnet_cidrs) : 0

  vpc_id                  = aws_vpc.this[0].id
  cidr_block              = var.public_subnet_cidrs[count.index]
  availability_zone       = data.aws_availability_zones.available.names[count.index]
  map_public_ip_on_launch = true

  tags = {
    Name = "${var.name}-public-${count.index + 1}"
  }

  lifecycle {
    precondition {
      condition     = length(var.public_subnet_cidrs) <= length(data.aws_availability_zones.available.names)
      error_message = "public_subnet_cidrs has more entries than the region has Availability Zones."
    }
  }
}

resource "aws_route_table" "public" {
  count = var.create_network ? 1 : 0

  vpc_id = aws_vpc.this[0].id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.this[0].id
  }

  tags = {
    Name = "${var.name}-public"
  }
}

resource "aws_route_table_association" "public" {
  count = var.create_network ? length(var.public_subnet_cidrs) : 0

  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public[0].id
}

resource "aws_security_group" "worker" {
  name_prefix = "${var.name}-worker-"
  description = "VST worker egress only"
  vpc_id      = local.worker_vpc_id

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = {
    Name = "${var.name}-worker"
  }

  lifecycle {
    precondition {
      condition     = var.create_network || (length(var.subnet_ids) > 0 && var.gateway_subnet_id != "")
      error_message = "When create_network=false, set subnet_ids and gateway_subnet_id."
    }
  }
}

resource "aws_security_group" "efs" {
  name_prefix = "${var.name}-efs-"
  description = "NFS from VST workers"
  vpc_id      = local.worker_vpc_id

  ingress {
    from_port       = 2049
    to_port         = 2049
    protocol        = "tcp"
    security_groups = [aws_security_group.worker.id]
  }

  tags = {
    Name = "${var.name}-efs"
  }
}
