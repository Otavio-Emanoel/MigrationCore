variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "orders_queue_name" {
  type    = string
  default = "orders-created"
}

variable "invoices_bucket_name" {
  type    = string
  default = "orders-invoices"
}

variable "audit_table_name" {
  type    = string
  default = "orders-audit"
}
