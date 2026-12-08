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
