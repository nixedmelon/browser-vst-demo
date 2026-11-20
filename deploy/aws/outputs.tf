output "efs_file_system_id" {
  value = aws_efs_file_system.plugins.id
}

output "efs_access_point_id" {
  value = aws_efs_access_point.worker.id
}

output "worker_role_name" {
  value = aws_iam_role.worker.name
}

output "worker_launch_template_id" {
  value = aws_launch_template.worker.id
}

output "worker_ami_id" {
  value = local.worker_ami_id
}

output "gateway_subnet_id" {
  value = local.gateway_subnet_id
}

output "worker_subnet_ids" {
  value = local.worker_subnet_ids
}

output "gateway_runtime_parameter_name" {
  value = aws_ssm_parameter.gateway_runtime.name
}

output "gateway_role_name" {
  value = aws_iam_role.gateway.name
}

output "gateway_instance_profile_name" {
  value = aws_iam_instance_profile.gateway.name
}

output "deadline_sweeper_function_name" {
  value = aws_lambda_function.deadline_sweeper.function_name
}

output "gateway_instance_id" {
  value = aws_instance.gateway.id
}

output "gateway_private_ip" {
  value = aws_instance.gateway.private_ip
}

output "gateway_public_ip" {
  value = aws_eip.gateway.public_ip
}

output "gateway_artifacts_bucket" {
  value = aws_s3_bucket.gateway_artifacts.id
}

output "cloudflare_api_token_parameter" {
  value = local.cloudflare_api_token_parameter
}
