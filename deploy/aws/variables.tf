variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "name" {
  type    = string
  default = "vst-browser-demo"
}

variable "ami_id" {
  type        = string
  default     = ""
  description = "Optional worker AMI override; defaults to the newest available vst-browser-demo-worker-* AMI in the account"
}

variable "create_network" {
  type        = bool
  default     = true
  description = "Create a VPC with public subnets for the gateway and workers; set false to use existing subnet_ids and gateway_subnet_id"
}

variable "vpc_cidr" {
  type    = string
  default = "10.42.0.0/16"
}

variable "public_subnet_cidrs" {
  type        = list(string)
  default     = ["10.42.1.0/24", "10.42.2.0/24"]
  description = "Public subnet CIDRs, one per Availability Zone; workers and the gateway run here"

  validation {
    condition     = length(var.public_subnet_cidrs) >= 2
    error_message = "Provide at least two public subnet CIDRs."
  }
}

variable "subnet_ids" {
  type        = list(string)
  default     = []
  description = "Existing worker subnets; required when create_network=false. Private subnets need NAT egress."
}

variable "worker_instance_type" {
  type    = string
  default = "c5.2xlarge"
}

variable "gateway_url" {
  type        = string
  description = "Worker tunnel URL, e.g. wss://gateway.example.com/api/workers/tunnel"
}

variable "worker_token_parameter" {
  type        = string
  description = "SSM SecureString parameter containing the worker tunnel token"
}

variable "catalog_version" {
  type    = string
  default = "dev"
}

variable "worker_version" {
  type    = string
  default = "dev"
}

variable "key_name" {
  type    = string
  default = ""
}

variable "gateway_subnet_id" {
  type        = string
  default     = ""
  description = "Existing public subnet for the gateway host; required when create_network=false"
}

variable "gateway_domain" {
  type        = string
  description = "Public DNS name for the gateway, e.g. vst.example.com; point an A record at the gateway EIP"
}

variable "gateway_acme_email" {
  type        = string
  default     = ""
  description = "Optional ACME account email for Caddy"
}

variable "gateway_instance_type" {
  type    = string
  default = "t4g.nano"
}

variable "gateway_ami_id" {
  type        = string
  default     = ""
  description = "Override the default Ubuntu 22.04 arm64 AMI; required if gateway_instance_type is not arm64"
}

variable "gateway_root_volume_size" {
  type    = number
  default = 8
}

variable "gateway_binary_path" {
  type        = string
  default     = "../../bin/gateway-linux-arm64"
  description = "Local linux/arm64 gateway binary; run mise run build-gateway-host first"
}

variable "caddy_binary_path" {
  type        = string
  default     = "../../bin/caddy-linux-arm64"
  description = "Local linux/arm64 Caddy binary with the Cloudflare DNS module; run mise run build-caddy-host first"
}

variable "web_bundle_dir" {
  type        = string
  default     = "../../web/build"
  description = "Local SvelteKit static build directory served by the gateway Caddy"
}

variable "gateway_allowed_origins" {
  type        = string
  default     = "*"
  description = "Browser WebSocket origins allowed by the gateway"
}

variable "cloudflare_api_token_parameter" {
  type        = string
  default     = ""
  description = "SSM SecureString containing the Cloudflare API token with Zone:Read and DNS:Edit; defaults to /<name>/cloudflare-api-token"
}

