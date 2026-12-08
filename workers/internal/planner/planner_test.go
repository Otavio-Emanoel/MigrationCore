package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

func buildFixtureConfigYAML() string {
	return `
schema_version: "1.0"
project:
  name: "orders-service-migration"
legacy:
  repo_path: "./orders-legacy"
  language: "java"
  database:
    migrations_dir: "./orders-legacy/db/migrations"
target:
  repo_path: "./orders-target"
  language: "go"
  database:
    migrations_dir: "./orders-target/migrations"
  terraform:
    enabled: true
    dir: "./orders-target/infra/terraform"
    var_files: ["localstack.tfvars"]
discovery:
  strategy: "hybrid"
  openapi_path: "./orders-legacy/openapi.yaml"
  include_paths: ["src/main/java/**", "internal/**"]
  max_cases_per_endpoint: 5
  generate_negative_cases: true
validation:
  seed_sql: ["./shared/seed_customers.sql"]
  reset_between_cases: true
  load_profile:
    enabled: true
    duration_seconds: 15
    concurrency: 10
ai:
  provider: "claude-code"
`
}

func TestDiscoverHybridFixturesAndDeterminism(t *testing.T) {
	t.Parallel()

	cfg, _, err := config.Parse([]byte(buildFixtureConfigYAML()))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}

	baseDir := filepath.Join("..", "..", "testdata")
	fixedTime := time.Date(2026, 12, 7, 21, 5, 12, 0, time.UTC)

	var evBuf bytes.Buffer
	em := ipc.NewEmitter(&evBuf, "worker", "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b", 0)

	out1, err := Discover(context.Background(), cfg, DiscoverOptions{
		BaseDir: baseDir,
		RunID:   "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		Emitter: em,
		Now:     func() time.Time { return fixedTime },
	})
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}

	if len(out1.DriftFindings) != 0 {
		t.Errorf("expected zero structural drift between matching orders fixtures, got %+v", out1.DriftFindings)
	}
	if len(out1.Plan.SourceContracts.HTTPRoutes) != 2 {
		t.Fatalf("expected 2 merged HTTP routes, got %+v", out1.Plan.SourceContracts.HTTPRoutes)
	}
	for _, r := range out1.Plan.SourceContracts.HTTPRoutes {
		if r.SourceOrigin != "both" {
			t.Errorf("expected route %s %s origin='both', got %q", r.Method, r.Path, r.SourceOrigin)
		}
	}

	if !slices.Equal(out1.Plan.SourceContracts.PostgresTables, []string{"customers", "order_items", "orders"}) {
		t.Errorf("unexpected postgres tables: %v", out1.Plan.SourceContracts.PostgresTables)
	}
	if !slices.Equal(out1.Plan.SourceContracts.AWSResources.SQSQueues, []string{"orders-created", "orders-created-dlq"}) {
		t.Errorf("unexpected SQS queues: %v", out1.Plan.SourceContracts.AWSResources.SQSQueues)
	}
	if !slices.Equal(out1.Plan.SourceContracts.AWSResources.S3Buckets, []string{"orders-invoices"}) {
		t.Errorf("unexpected S3 buckets: %v", out1.Plan.SourceContracts.AWSResources.S3Buckets)
	}
	if !slices.Equal(out1.Plan.SourceContracts.AWSResources.DynamoDBTables, []string{"orders-audit"}) {
		t.Errorf("unexpected DynamoDB tables: %v", out1.Plan.SourceContracts.AWSResources.DynamoDBTables)
	}

	// Expected 4 cases: GET positive + GET 404 negative + POST positive + POST negative.
	if len(out1.Plan.Cases) != 4 {
		t.Fatalf("expected 4 synthesized cases, got %d (%+v)", len(out1.Plan.Cases), out1.Plan.Cases)
	}
	if len(out1.Plan.LoadScenarios) != 1 || out1.Plan.LoadScenarios[0].Path != "/v1/orders/ord-seed-001" {
		t.Errorf("unexpected load scenarios: %+v", out1.Plan.LoadScenarios)
	}

	// Determinism check: second run must produce identical JSON bytes.
	out2, err := Discover(context.Background(), cfg, DiscoverOptions{
		BaseDir: baseDir,
		RunID:   "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		Now:     func() time.Time { return fixedTime },
	})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(out1.Plan)
	b2, _ := json.Marshal(out2.Plan)
	if !bytes.Equal(b1, b2) {
		t.Fatal("Discover output is not deterministic across identical runs")
	}
}

func TestDiscoverDetectsStructuralDriftAndZeroContracts(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	legacyDir := filepath.Join(tmp, "legacy")
	targetDir := filepath.Join(tmp, "target")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty repos must return ErrZeroContracts.
	emptyYAML := `
schema_version: "1.0"
project:
  name: "empty-proj"
legacy:
  repo_path: "./legacy"
  language: "go"
target:
  repo_path: "./target"
  language: "go"
discovery:
  strategy: "treesitter"
ai:
  provider: "claude-code"
`
	cfgEmpty, _, err := config.Parse([]byte(emptyYAML))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(context.Background(), cfgEmpty, DiscoverOptions{BaseDir: tmp, RunID: "run-1"}); !errors.Is(err, ErrZeroContracts) {
		t.Fatalf("expected ErrZeroContracts, got %v", err)
	}

	// Add a route only to legacy -> must report missing_in_target drift.
	if err := os.WriteFile(filepath.Join(legacyDir, "routes.go"), []byte(`package main
import "net/http"
func init() { http.HandleFunc("GET /v1/health", nil); http.HandleFunc("POST /v1/orders", nil) }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "routes.go"), []byte(`package main
import "net/http"
func init() { http.HandleFunc("GET /v1/health", nil) }
`), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := Discover(context.Background(), cfgEmpty, DiscoverOptions{BaseDir: tmp, RunID: "run-2"})
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(out.DriftFindings) != 1 || out.DriftFindings[0].Kind != "missing_in_target" || out.DriftFindings[0].Resource != "POST /v1/orders" {
		t.Errorf("expected missing_in_target for POST /v1/orders, got %+v", out.DriftFindings)
	}
}
