package iac

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestParseTargetTerraformAndLegacyCompose(t *testing.T) {
	t.Parallel()

	targetRoot := filepath.Join("..", "..", "..", "testdata", "orders-target")
	targetRes, err := ParseRepo(targetRoot, "infra/terraform", []string{"localstack.tfvars"})
	if err != nil {
		t.Fatalf("ParseRepo target failed: %v", err)
	}

	if !slices.Equal(targetRes.AWSResources.SQSQueues, []string{"orders-created", "orders-created-dlq"}) {
		t.Errorf("unexpected SQS queues: %v", targetRes.AWSResources.SQSQueues)
	}
	if !slices.Equal(targetRes.AWSResources.S3Buckets, []string{"orders-invoices"}) {
		t.Errorf("unexpected S3 buckets: %v", targetRes.AWSResources.S3Buckets)
	}
	if !slices.Equal(targetRes.AWSResources.DynamoDBTables, []string{"orders-audit"}) {
		t.Errorf("unexpected DynamoDB tables: %v", targetRes.AWSResources.DynamoDBTables)
	}

	legacyRoot := filepath.Join("..", "..", "..", "testdata", "orders-legacy")
	legacyRes, err := ParseRepo(legacyRoot, "", nil)
	if err != nil {
		t.Fatalf("ParseRepo legacy compose failed: %v", err)
	}
	for _, wantVar := range []string{"ORDER_STORAGE_DIR", "RABBITMQ_URL", "SPRING_PROFILES_ACTIVE"} {
		if !slices.Contains(legacyRes.EnvVars, wantVar) {
			t.Errorf("missing compose env var %q in %v", wantVar, legacyRes.EnvVars)
		}
	}
}

func TestParseTerraformTextUnquotedVarReferences(t *testing.T) {
	t.Parallel()

	hcl := `
variable "orders_queue_name" { default = "orders-created" }
variable "invoices_bucket_name" { default = "orders-invoices" }
variable "audit_table_name" { default = "orders-audit" }

resource "aws_sqs_queue" "orders_dlq" {
  name = "${var.orders_queue_name}-dlq"
}
resource "aws_sqs_queue" "orders_created" {
  name = var.orders_queue_name
  redrive_policy = "{}"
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
`
	res := ParseTerraformText(hcl, nil)
	if !slices.Equal(res.SQSQueues, []string{"orders-created", "orders-created-dlq"}) {
		t.Errorf("SQSQueues = %v, want [orders-created orders-created-dlq]", res.SQSQueues)
	}
	if !slices.Equal(res.S3Buckets, []string{"orders-invoices"}) {
		t.Errorf("S3Buckets = %v, want [orders-invoices]", res.S3Buckets)
	}
	if !slices.Equal(res.DynamoDBTables, []string{"orders-audit"}) {
		t.Errorf("DynamoDBTables = %v, want [orders-audit]", res.DynamoDBTables)
	}
}
