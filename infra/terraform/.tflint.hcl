# TFLint configuration. `tflint --init` installs the pinned AWS ruleset, which
# checks provider-specific values (instance classes, regions, ...) that
# `terraform validate` does not.
plugin "terraform" {
  enabled = true
  preset  = "recommended"
}

plugin "aws" {
  enabled = true
  version = "0.50.0"
  source  = "github.com/terraform-linters/tflint-ruleset-aws"
}
