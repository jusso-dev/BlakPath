terraform {
  required_version = ">= 1.6.0"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 5.40.0"
    }
  }
}

provider "aws" {
  region = "ap-southeast-2"
}

variable "organisation_id" {
  type = string
}

variable "tenant_slug" {
  type = string
}

variable "workload_role_arns" {
  type = list(string)
}

variable "s3_bucket_arns" {
  type        = list(string)
  default     = ["arn:aws:s3:::blakpath-evidence", "arn:aws:s3:::blakpath-quarantine"]
  description = "ARNs of BlakPath's evidence and quarantine S3 buckets."

  validation {
    condition = length(var.s3_bucket_arns) > 0 && alltrue([
      for arn in var.s3_bucket_arns : can(regex("^arn:aws:s3:::[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$", arn))
    ])
    error_message = "Each s3_bucket_arns entry must be an explicit S3 bucket ARN without wildcards or paths."
  }
}

data "aws_caller_identity" "current" {}

resource "aws_kms_key" "tenant" {
  description              = "BlakPath managed key for ${var.tenant_slug}"
  key_usage                = "ENCRYPT_DECRYPT"
  customer_master_key_spec = "SYMMETRIC_DEFAULT"
  enable_key_rotation      = true
  deletion_window_in_days  = 30
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "AccountAdmin"
        Effect    = "Allow"
        Principal = { AWS = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:root" }
        Action    = "kms:*"
        Resource  = "*"
      },
      {
        Sid       = "BlakPathEnvelope"
        Effect    = "Allow"
        Principal = { AWS = var.workload_role_arns }
        Action    = ["kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey"]
        Resource  = "*"
        Condition = {
          StringEquals = {
            "kms:EncryptionContext:org_id" = var.organisation_id
            "aws:PrincipalAccount"         = data.aws_caller_identity.current.account_id
          }
        }
      },
      {
        Sid       = "BlakPathDescribe"
        Effect    = "Allow"
        Principal = { AWS = var.workload_role_arns }
        Action    = "kms:DescribeKey"
        Resource  = "*"
        Condition = {
          StringEquals = {
            "aws:PrincipalAccount" = data.aws_caller_identity.current.account_id
          }
        }
      },
      {
        Sid       = "BlakPathObjectSse"
        Effect    = "Allow"
        Principal = { AWS = var.workload_role_arns }
        Action    = ["kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey"]
        Resource  = "*"
        Condition = {
          StringEquals = {
            "aws:PrincipalAccount" = data.aws_caller_identity.current.account_id
            "kms:ViaService"       = "s3.ap-southeast-2.amazonaws.com"
          }
          StringLike = {
            "kms:EncryptionContext:aws:s3:arn" = [
              for arn in var.s3_bucket_arns : "${arn}/${var.organisation_id}/*"
            ]
          }
        }
      }
    ]
  })
}

resource "aws_kms_alias" "tenant" {
  name          = "alias/blakpath-tenant-${var.tenant_slug}"
  target_key_id = aws_kms_key.tenant.key_id
}

output "key_arn" {
  value = aws_kms_key.tenant.arn
}
