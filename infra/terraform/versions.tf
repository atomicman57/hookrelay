terraform {
  required_version = ">= 1.10"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.6"
    }
  }

  # Remote state: copy backend.tf.example to backend.tf and fill in your bucket.
}

provider "aws" {
  region = var.region

  default_tags {
    tags = {
      Project   = "hookrelay"
      ManagedBy = "terraform"
      Env       = var.env
    }
  }
}
