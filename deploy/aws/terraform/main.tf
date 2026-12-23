terraform {
  required_version = ">= 1.5.0"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region = var.aws_region
}

variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "app_name" {
  type    = string
  default = "chartes"
}

variable "image_uri" {
  type        = string
  description = "ECR image URI for Chartes (mirror ghcr.io/chartes-ai/chartes into ECR for App Runner)"
}

variable "chartes_token" {
  type      = string
  sensitive = true
}

variable "public_url" {
  type    = string
  default = ""
}

resource "aws_s3_bucket" "deliverables" {
  bucket_prefix = "${var.app_name}-deliverables-"
}

resource "aws_s3_bucket_public_access_block" "deliverables" {
  bucket                  = aws_s3_bucket.deliverables.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_iam_role" "apprunner_instance" {
  name = "${var.app_name}-apprunner-instance"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "tasks.apprunner.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_secretsmanager_secret" "token" {
  name_prefix = "${var.app_name}-token-"
}

resource "aws_secretsmanager_secret_version" "token" {
  secret_id     = aws_secretsmanager_secret.token.id
  secret_string = var.chartes_token
}

resource "aws_iam_role_policy" "s3_sync" {
  name = "${var.app_name}-s3-and-secrets"
  role = aws_iam_role.apprunner_instance.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["s3:PutObject", "s3:GetObject", "s3:ListBucket"]
        Resource = [aws_s3_bucket.deliverables.arn, "${aws_s3_bucket.deliverables.arn}/*"]
      },
      {
        Effect   = "Allow"
        Action   = ["secretsmanager:GetSecretValue"]
        Resource = [aws_secretsmanager_secret.token.arn]
      }
    ]
  })
}

resource "aws_apprunner_service" "chartes" {
  service_name = var.app_name

  source_configuration {
    auto_deployments_enabled = false
    image_repository {
      image_identifier      = var.image_uri
      image_repository_type = "ECR"
      image_configuration {
        port = "4200"
        runtime_environment_variables = {
          PORT                 = "4200"
          PUBLIC_URL           = var.public_url
          CHARTES_PRIVATE_MODE = "true"
          CHARTES_S3_BUCKET    = aws_s3_bucket.deliverables.bucket
          CHARTES_S3_REGION    = var.aws_region
          CHARTES_S3_PREFIX    = "chartes"
        }
        runtime_environment_secrets = {
          CHARTES_TOKEN = aws_secretsmanager_secret.token.arn
        }
      }
    }
  }

  instance_configuration {
    cpu               = "1024"
    memory            = "2048"
    instance_role_arn = aws_iam_role.apprunner_instance.arn
  }

  health_check_configuration {
    protocol            = "HTTP"
    path                = "/readyz"
    interval            = 10
    timeout             = 5
    healthy_threshold   = 1
    unhealthy_threshold = 3
  }
}

output "service_url" {
  value = "https://${aws_apprunner_service.chartes.service_url}"
}

output "s3_bucket" {
  value = aws_s3_bucket.deliverables.bucket
}
