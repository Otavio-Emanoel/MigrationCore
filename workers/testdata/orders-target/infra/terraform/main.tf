variable "env_prefix" {
  default = "local"
}

resource "aws_sqs_queue" "orders_dlq" {
  name = "orders-created-dlq"
}

resource "aws_sqs_queue" "orders_created" {
  name           = "orders-created"
  redrive_policy = jsonencode({ deadLetterTargetArn = aws_sqs_queue.orders_dlq.arn })
}

resource "aws_s3_bucket" "invoices" {
  bucket = "${var.bucket_prefix}-invoices"
}

resource "aws_dynamodb_table" "audit" {
  name = "orders-audit"
}
