resource "aws_efs_file_system" "plugins" {
  creation_token   = "${var.name}-plugins"
  encrypted        = true
  throughput_mode  = "elastic"
  performance_mode = "generalPurpose"

  lifecycle_policy {
    transition_to_ia = "AFTER_30_DAYS"
  }

  tags = {
    Name = "${var.name}-plugins"
  }
}

resource "aws_efs_mount_target" "plugins" {
  for_each = toset(local.worker_subnet_ids)

  file_system_id  = aws_efs_file_system.plugins.id
  subnet_id       = each.value
  security_groups = [aws_security_group.efs.id]
}

resource "aws_efs_access_point" "worker" {
  file_system_id = aws_efs_file_system.plugins.id

  posix_user {
    uid = 1500
    gid = 1500
  }

  root_directory {
    path = "/vst-demo"
    creation_info {
      owner_uid   = 1500
      owner_gid   = 1500
      permissions = "0755"
    }
  }

  tags = {
    Name = "${var.name}-worker"
  }
}
