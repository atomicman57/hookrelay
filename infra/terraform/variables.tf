variable "region" {
  description = "AWS region."
  type        = string
  default     = "eu-west-2"
}

variable "env" {
  description = "Environment name, used in resource names."
  type        = string
  default     = "demo"
}

variable "image" {
  description = "Container image for relay, e.g. ghcr.io/<owner>/hookrelay:v0.1.0."
  type        = string
}

variable "vpc_cidr" {
  description = "CIDR for the VPC."
  type        = string
  default     = "10.40.0.0/16"
}

variable "api_desired_count" {
  description = "API tasks (stateless, behind the ALB)."
  type        = number
  default     = 2
}

variable "worker_desired_count" {
  description = "Worker tasks. No autoscaling in v1: CPU is a poor signal for I/O-bound delivery (blueprint 9)."
  type        = number
  default     = 2
}

variable "task_cpu" {
  description = "Fargate CPU units per task."
  type        = number
  default     = 256
}

variable "task_memory" {
  description = "Fargate memory (MiB) per task."
  type        = number
  default     = 512
}

variable "db_instance_class" {
  description = "RDS instance class."
  type        = string
  default     = "db.t4g.micro"
}

variable "db_allocated_storage" {
  description = "RDS storage in GiB."
  type        = number
  default     = 20
}

variable "db_multi_az" {
  description = "Run RDS Multi-AZ (doubles the database cost)."
  type        = bool
  default     = false
}

variable "db_backup_retention_days" {
  description = "Automated backup retention."
  type        = number
  default     = 7
}

variable "deletion_protection" {
  description = "Protect the database from deletion. Set false only for throwaway environments."
  type        = bool
  default     = true
}

variable "certificate_arn" {
  description = "ACM certificate for HTTPS on the ALB. Empty = plain HTTP listener (demo only)."
  type        = string
  default     = ""
}

variable "allowed_ingress_cidrs" {
  description = "CIDRs allowed to reach the ALB."
  type        = list(string)
  default     = ["0.0.0.0/0"]
}

variable "log_retention_days" {
  description = "CloudWatch log retention."
  type        = number
  default     = 30
}
