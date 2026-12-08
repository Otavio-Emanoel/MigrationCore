output "orders_queue_url" {
  value = aws_sqs_queue.orders_created.url
}

output "orders_dlq_url" {
  value = aws_sqs_queue.orders_dlq.url
}

output "invoices_bucket_name" {
  value = aws_s3_bucket.invoices.bucket
}

output "orders_audit_table" {
  value = aws_dynamodb_table.orders_audit.name
}
