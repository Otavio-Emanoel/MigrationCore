resource "aws_sqs_queue" "orders_dlq" {
  name = "${var.orders_queue_name}-dlq"
}

resource "aws_sqs_queue" "orders_created" {
  name = var.orders_queue_name
  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.orders_dlq.arn
    maxReceiveCount     = 3
  })
}

resource "aws_s3_bucket" "invoices" {
  bucket = var.invoices_bucket_name
}

resource "aws_dynamodb_table" "orders_audit" {
  name         = var.audit_table_name
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "order_id"

  attribute {
    name = "order_id"
    type = "S"
  }
}
