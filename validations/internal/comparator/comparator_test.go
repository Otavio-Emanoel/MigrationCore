package comparator

import (
	"testing"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

func testConfigForComparator(t *testing.T) *config.Config {
	t.Helper()
	cfg, _, err := config.Parse([]byte(`
schema_version: "1.0"
project:
  name: "orders-service-migration"
legacy:
  repo_path: "./legacy"
  language: "java"
target:
  repo_path: "./target"
  language: "go"
normalization:
  ignore_json_paths:
    - "$.order_id"
    - "$.created_at"
    - "$.items[*].item_id"
  regex_scrubbers:
    - name: "uuid"
      pattern: "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
      replacement: "<UUID>"
  unordered_array_paths:
    - path: "$.items"
      sort_by: "sku"
  float_epsilon: 0.001
  timestamp_tolerance_ms: 5000
  header_whitelist:
    - "Content-Type"
    - "X-Order-Version"
parity_score:
  min_score: 98.0
  fail_on_blocking_mismatch: true
  weights:
    http: 0.40
    postgres: 0.25
    sqs: 0.15
    s3: 0.10
    dynamodb: 0.05
    latency: 0.05
validation:
  load_profile:
    enabled: true
    duration_seconds: 15
    concurrency: 10
    max_p95_regression_pct: 25.0
    max_error_rate_pct: 0.5
ai:
  provider: "claude-code"
`))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}
	return cfg
}

func TestNormalizerDynamicFieldsArraysAndTolerances(t *testing.T) {
	t.Parallel()
	cfg := testConfigForComparator(t)
	norm, err := NewNormalizer(cfg.Normalization)
	if err != nil {
		t.Fatalf("NewNormalizer failed: %v", err)
	}

	legBody := map[string]any{
		"order_id":    "11111111-1111-4111-8111-111111111111",
		"created_at":  "2026-12-07T21:00:00Z",
		"verified_at": "2026-12-07T21:00:01.000Z",
		"trace_ref":   "req-99999999-aaaa-4bbb-8ccc-111111111111",
		"status":      "CONFIRMED",
		"total":       109.8001,
		"invoice_url": "http://legacy:8080/inv/1",
		"items": []any{
			map[string]any{"item_id": "a1", "sku": "SKU-B", "qty": 1},
			map[string]any{"item_id": "a2", "sku": "SKU-A", "qty": 2},
		},
	}

	tgtBody := map[string]any{
		"order_id":    "22222222-2222-4222-8222-222222222222",
		"created_at":  "2026-12-07T21:00:45Z",
		"verified_at": "2026-12-07T21:00:03.500Z", // within 5000ms tolerance
		"trace_ref":   "req-88888888-bbbb-4ccc-8ddd-222222222222",
		"status":      "CONFIRMED",
		"total":       109.8005, // within float_epsilon 0.001
		"invoice_url": "http://target:8080/inv/99",
		"items": []any{
			map[string]any{"item_id": "z9", "sku": "SKU-A", "qty": 2},
			map[string]any{"item_id": "z8", "sku": "SKU-B", "qty": 1},
		},
	}

	diff := norm.CompareHTTP(
		201, 201, 18.4, 11.2,
		map[string]string{"content-type": "application/json", "Date": "Mon, 07 Dec 2026 21:00:00 GMT"},
		map[string]string{"Content-Type": "application/json", "Server": "chi"},
		legBody, tgtBody,
		[]string{"$.invoice_url"},
	)

	if !diff.Matched {
		t.Fatalf("expected normalized payloads and headers to match, got jsonDiffs=%+v headerDiffs=%+v", diff.JSONDiffs, diff.HeaderDiffs)
	}
	if len(diff.NormalizedFields) != 4 {
		t.Errorf("expected 4 normalized fields recorded, got %v", diff.NormalizedFields)
	}

	// Now introduce an intentional status mismatch + header mismatch.
	tgtBody["status"] = "PENDING"
	badDiff := norm.CompareHTTP(
		201, 201, 18.4, 11.2,
		map[string]string{"Content-Type": "application/json", "X-Order-Version": "v1"},
		map[string]string{"Content-Type": "application/json", "X-Order-Version": "v2"},
		legBody, tgtBody,
		[]string{"$.invoice_url"},
	)
	if badDiff.Matched || len(badDiff.JSONDiffs) != 1 || badDiff.JSONDiffs[0].Path != "$.status" || len(badDiff.HeaderDiffs) != 1 {
		t.Fatalf("expected $.status and X-Order-Version diffs, got json=%+v hdr=%+v", badDiff.JSONDiffs, badDiff.HeaderDiffs)
	}
}

func TestCompareSideEffectsAndParityScorer(t *testing.T) {
	t.Parallel()
	cfg := testConfigForComparator(t)
	norm, err := NewNormalizer(cfg.Normalization)
	if err != nil {
		t.Fatal(err)
	}

	probes := contracts.SideEffectProbes{
		PostgresTables: []string{"orders"},
		SQSQueues:      []string{"orders-created", "orders-created-dlq"},
		S3Buckets:      []string{"orders-invoices"},
		DynamoDBTables: []string{"orders-audit"},
	}

	legBefore := NewEmptySnapshot()
	tgtBefore := NewEmptySnapshot()

	legAfter := NewEmptySnapshot()
	legAfter.PostgresRows["orders"] = []map[string]any{
		{"order_id": "111", "status": "CONFIRMED", "total_amount": 109.8},
	}
	legAfter.SQSQueues["orders-created"] = SQSQueueSnapshot{QueueName: "orders-created", MessagesCount: 1, DLQName: "orders-created-dlq", DLQCount: 0}
	legAfter.S3Buckets["orders-invoices"] = []S3ObjectSnapshot{{Key: "inv-1.pdf", SizeBytes: 120, ContentType: "application/pdf", SHA256: "abc"}}
	legAfter.DynamoDBTables["orders-audit"] = []map[string]any{{"order_id": "111", "event": "CREATED"}}

	tgtAfter := NewEmptySnapshot()
	tgtAfter.PostgresRows["orders"] = []map[string]any{
		{"order_id": "999", "status": "CONFIRMED", "total_amount": 109.8},
	}
	// Intentional failure: SQS routed message to DLQ instead of main queue.
	tgtAfter.SQSQueues["orders-created"] = SQSQueueSnapshot{QueueName: "orders-created", MessagesCount: 0, DLQName: "orders-created-dlq", DLQCount: 1}
	tgtAfter.S3Buckets["orders-invoices"] = []S3ObjectSnapshot{{Key: "inv-9.pdf", SizeBytes: 120, ContentType: "application/pdf", SHA256: "abc"}}
	tgtAfter.DynamoDBTables["orders-audit"] = []map[string]any{{"order_id": "999", "event": "CREATED"}}

	se := CompareSideEffects(probes, legBefore, legAfter, tgtBefore, tgtAfter, norm)
	if !se.Postgres.Matched || !se.S3.Matched || !se.DynamoDB.Matched {
		t.Fatalf("expected Postgres, S3, and DynamoDB to match, got %+v", se)
	}
	if se.SQS.Matched || se.SQS.QueueDiffs[0].TargetDLQCount != 1 {
		t.Fatalf("expected SQS DLQ failure detected, got %+v", se.SQS)
	}

	httpDiff := norm.CompareHTTP(201, 201, 18.0, 11.0, nil, nil,
		map[string]any{"status": "CONFIRMED"},
		map[string]any{"status": "PENDING"},
		nil,
	)

	report, err := BuildParityReport(
		"0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		1,
		"deadbeef",
		cfg,
		[]CaseEvaluationInput{
			{
				Case: contracts.TestCase{
					ID:               "TC-001",
					Name:             "Create order",
					Blocking:         true,
					Weight:           2.0,
					SideEffectProbes: probes,
				},
				HTTP:        httpDiff,
				SideEffects: se,
			},
			{
				Case: contracts.TestCase{
					ID:               "TC-002",
					Name:             "Empty items 422",
					Blocking:         true,
					Weight:           1.0,
					SideEffectProbes: contracts.SideEffectProbes{PostgresTables: []string{"orders"}},
				},
				HTTP: contracts.HTTPDiffResult{
					Matched:          true,
					LegacyStatus:     422,
					TargetStatus:     422,
					JSONDiffs:        []contracts.JSONDiff{},
					HeaderDiffs:      []contracts.HeaderDiff{},
					NormalizedFields: []string{},
				},
				SideEffects: contracts.SideEffectsResult{
					Postgres: contracts.PostgresSideEffect{Matched: true, TableDiffs: []contracts.PostgresTableDiff{}},
					SQS:      contracts.SQSSideEffect{Matched: true, QueueDiffs: []contracts.SQSQueueDiff{}},
					S3:       contracts.S3SideEffect{Matched: true, BucketDiffs: []contracts.S3BucketDiff{}},
					DynamoDB: contracts.DynamoDBSideEffect{Matched: true, TableDiffs: []contracts.DynamoDBTableDiff{}},
				},
			},
		},
		contracts.LoadMetrics{
			Enabled:     true,
			Passed:      true,
			LegacyP95MS: 20.0,
			TargetP95MS: 22.0, // within 25% regression limit -> latency raw score 100
		},
		contracts.InfraDiagnostics{TFLocalApplied: true, TFLocalResourcesCount: 4},
		1500,
	)
	if err != nil {
		t.Fatalf("BuildParityReport failed: %v", err)
	}
	if report.Status != "FAILED" || report.Summary.Passed || report.Summary.BlockingMismatches != 2 {
		t.Fatalf("unexpected failed report summary: %+v", report.Summary)
	}

	// Verify weight renormalization when only http + postgres are active -> passing score must hit 100.0.
	reportRenorm, err := BuildParityReport(
		"0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		2,
		"cafebabe",
		cfg,
		[]CaseEvaluationInput{
			{
				Case: contracts.TestCase{
					ID:               "TC-002",
					Name:             "Empty items 422",
					Blocking:         true,
					Weight:           1.0,
					SideEffectProbes: contracts.SideEffectProbes{PostgresTables: []string{"orders"}},
				},
				HTTP: contracts.HTTPDiffResult{
					Matched: true, LegacyStatus: 422, TargetStatus: 422,
					JSONDiffs: []contracts.JSONDiff{}, HeaderDiffs: []contracts.HeaderDiff{}, NormalizedFields: []string{},
				},
				SideEffects: contracts.SideEffectsResult{
					Postgres: contracts.PostgresSideEffect{Matched: true, TableDiffs: []contracts.PostgresTableDiff{}},
					SQS:      contracts.SQSSideEffect{Matched: true, QueueDiffs: []contracts.SQSQueueDiff{}},
					S3:       contracts.S3SideEffect{Matched: true, BucketDiffs: []contracts.S3BucketDiff{}},
					DynamoDB: contracts.DynamoDBSideEffect{Matched: true, TableDiffs: []contracts.DynamoDBTableDiff{}},
				},
			},
		},
		contracts.LoadMetrics{Enabled: false},
		contracts.InfraDiagnostics{},
		500,
	)
	if err != nil {
		t.Fatalf("BuildParityReport renorm failed: %v", err)
	}
	if reportRenorm.Status != "PASSED" || reportRenorm.Summary.ParityScore != 100.0 {
		t.Fatalf("expected renormalized score 100.0 PASSED, got %+v", reportRenorm.Summary)
	}
}
