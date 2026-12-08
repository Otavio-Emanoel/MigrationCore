package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTestPlanValidateAndAtomicRoundTrip(t *testing.T) {
	t.Parallel()

	plan := TestPlan{
		SchemaVersion: SchemaVersion,
		RunID:         "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		GeneratedAt:   time.Date(2026, 12, 7, 21, 5, 12, 0, time.UTC),
		SourceContracts: SourceContracts{
			HTTPRoutes: []HTTPRoute{
				{Method: "POST", Path: "/v1/orders", SourceOrigin: "both", ResponseStatuses: []int{201, 422}},
			},
			PostgresTables: []string{"customers", "orders"},
			AWSResources: AWSResources{
				SQSQueues:      []string{"orders-created", "orders-created-dlq"},
				S3Buckets:      []string{"orders-invoices"},
				DynamoDBTables: []string{"orders-audit"},
			},
			EnvVars: []string{"DATABASE_URL", "SQS_ORDERS_QUEUE_URL"},
		},
		Seed: SeedConfig{
			SQLFiles:          []string{"./examples/shared/seed_customers.sql"},
			ResetBetweenCases: true,
		},
		Cases: []TestCase{
			{
				ID:               "TC-001",
				Name:             "Create order emits SQS and S3",
				Blocking:         true,
				Weight:           2.0,
				ResetStateBefore: true,
				Request: HTTPRequestSpec{
					Method:  "POST",
					Path:    "/v1/orders",
					Headers: map[string]string{"Content-Type": "application/json"},
					Query:   map[string]string{},
					Body:    map[string]any{"customer_id": "cust-100"},
				},
				SideEffectProbes: SideEffectProbes{
					PostgresTables: []string{"orders"},
					SQSQueues:      []string{"orders-created"},
					S3Buckets:      []string{"orders-invoices"},
					DynamoDBTables: []string{"orders-audit"},
				},
			},
		},
		LoadScenarios: []LoadScenario{
			{
				ID:              "LOAD-001",
				Method:          "GET",
				Path:            "/v1/orders/ord-seed-001",
				Headers:         map[string]string{"Accept": "application/json"},
				Body:            nil,
				DurationSeconds: 15,
				Concurrency:     10,
			},
		},
	}

	if err := plan.Validate(); err != nil {
		t.Fatalf("plan.Validate failed: %v", err)
	}

	outPath := filepath.Join(t.TempDir(), "nested", "test-plan.json")
	digest, err := WriteAtomicJSON(outPath, plan)
	if err != nil {
		t.Fatalf("WriteAtomicJSON failed: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])
	if digest != wantDigest {
		t.Errorf("digest = %q; want %q", digest, wantDigest)
	}

	loaded, err := ReadJSON[TestPlan](outPath)
	if err != nil {
		t.Fatalf("ReadJSON failed: %v", err)
	}
	if err := loaded.Validate(); err != nil {
		t.Fatalf("loaded.Validate failed: %v", err)
	}
	if loaded.Cases[0].ID != "TC-001" {
		t.Errorf("unexpected case id: %q", loaded.Cases[0].ID)
	}

	// Reject empty cases.
	bad := plan
	bad.Cases = nil
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for empty cases")
	}
}

func TestParityReportAndDiagnosticValidation(t *testing.T) {
	t.Parallel()

	report := ParityReport{
		SchemaVersion: SchemaVersion,
		RunID:         "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		Iteration:     1,
		CommitSHA:     "8d4a21f9",
		Status:        "FAILED",
		Summary: ParitySummary{
			ParityScore:        68.42,
			Passed:             false,
			TotalCases:         1,
			PassedCases:        0,
			FailedCases:        1,
			BlockingMismatches: 1,
			DurationMS:         1200,
		},
		Dimensions: map[string]DimensionScore{
			"http":     {Active: true, ConfiguredWeight: 0.40, EffectiveWeight: 0.40, RawScore: 50, WeightedContribution: 20, ChecksPassed: 1, ChecksTotal: 2},
			"postgres": {Active: true, ConfiguredWeight: 0.25, EffectiveWeight: 0.25, RawScore: 100, WeightedContribution: 25, ChecksPassed: 1, ChecksTotal: 1},
			"sqs":      {Active: false},
			"s3":       {Active: false},
			"dynamodb": {Active: false},
			"latency":  {Active: false},
		},
		Cases: []CaseParityResult{},
		InfraDiagnostics: InfraDiagnostics{
			TFLocalApplied: true,
			LegacyLogsTail: []string{},
			TargetLogsTail: []string{},
		},
	}

	if err := report.Validate(); err != nil {
		t.Fatalf("report.Validate failed: %v", err)
	}

	badReport := report
	badReport.Status = "UNKNOWN"
	if err := badReport.Validate(); err == nil {
		t.Fatal("expected error for invalid report status")
	}

	diag := DiagnosticPayload{
		SchemaVersion:      SchemaVersion,
		RunID:              report.RunID,
		Iteration:          1,
		TargetWorktree:     "/tmp/wt",
		FailureCategory:    "parity_mismatch",
		ParityScoreCurrent: 68.42,
		ParityScoreBest:    68.42,
		PreviousAttempts:   []PreviousAttemptSummary{},
		PrioritizedFailures: []PrioritizedFailure{
			{
				CaseID:               "TC-001",
				Severity:             "blocking",
				Dimension:            "http",
				Request:              map[string]any{"method": "POST"},
				LegacyObserved:       map[string]any{"status": 201},
				TargetObserved:       map[string]any{"status": 201},
				JSONDiff:             []JSONDiff{{Path: "$.status", Kind: "value_mismatch", LegacyValue: "CONFIRMED", TargetValue: "PENDING"}},
				SideEffectDiff:       map[string]any{},
				RedactedLogs:         []string{},
				SuspectedTargetFiles: []string{"internal/orders/handler.go"},
			},
		},
		AgentConstraints: AgentConstraints{
			AllowedPaths:        []string{"internal/**"},
			ForbiddenPaths:      []string{"config.yaml"},
			MaxFilesModified:    12,
			MaxDiffLines:        450,
			VerificationCommand: "go test ./...",
		},
	}

	if err := diag.Validate(); err != nil {
		t.Fatalf("diag.Validate failed: %v", err)
	}
}
