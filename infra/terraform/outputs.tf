output "api_url" {
  description = "Public URL of the API load balancer."
  value       = "${var.certificate_arn == "" ? "http" : "https"}://${aws_lb.api.dns_name}"
}

output "cluster_name" {
  value = aws_ecs_cluster.this.name
}

output "migrate_task_definition" {
  description = "Run once per schema change with `aws ecs run-task` (see README)."
  value       = aws_ecs_task_definition.relay["migrate"].arn
}

output "private_subnets" {
  value = module.vpc.private_subnets
}

output "app_security_group_id" {
  value = aws_security_group.app.id
}

output "db_endpoint" {
  value = aws_db_instance.postgres.address
}

output "database_url_secret_arn" {
  value = aws_secretsmanager_secret.database_url.arn
}
