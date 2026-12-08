//go:build integration

package provisioner_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
	"github.com/migrationcore/migrationcore/validations/internal/comparator"
	"github.com/migrationcore/migrationcore/validations/internal/provisioner"
	"github.com/migrationcore/migrationcore/validations/internal/replayer"
)

func TestTwinProvisioningDifferentialReplayAndCleanTeardown(t *testing.T) {
	if raw, err := os.ReadFile("/sys/fs/selinux/enforce"); err == nil && string(bytes.TrimSpace(raw)) == "1" {
		if os.Getenv("TESTCONTAINERS_RYUK_CONTAINER_PRIVILEGED") == "" {
			t.Setenv("TESTCONTAINERS_RYUK_CONTAINER_PRIVILEGED", "true")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	tmp := t.TempDir()
	legacyDir := filepath.Join(tmp, "legacy")
	targetDir := filepath.Join(tmp, "target")
	if err := os.MkdirAll(filepath.Join(legacyDir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(targetDir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}

	migrationSQL := `CREATE TABLE IF NOT EXISTS orders (
		id TEXT PRIMARY KEY,
		status TEXT NOT NULL
	);`
	if err := os.WriteFile(filepath.Join(legacyDir, "migrations", "001_init.sql"), []byte(migrationSQL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "migrations", "001_init.sql"), []byte(migrationSQL), 0o600); err != nil {
		t.Fatal(err)
	}

	// Minimal Python stdlib HTTP twin apps (legacy returns CONFIRMED, target returns PENDING).
	writePythonTwinApp(t, legacyDir, "CONFIRMED", "11111111-1111-4111-8111-111111111111")
	writePythonTwinApp(t, targetDir, "PENDING", "22222222-2222-4222-8222-222222222222")

	cfg, _, err := config.Parse([]byte(`
schema_version: "1.0"
project:
  name: "integration-twin-test"
legacy:
  repo_path: "./legacy"
  language: "java"
  internal_port: 8080
  healthcheck:
    path: "/healthz"
    expected_status: 200
    timeout_seconds: 45
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    migrations_dir: "./legacy/migrations"
target:
  repo_path: "./target"
  language: "go"
  internal_port: 8080
  healthcheck:
    path: "/healthz"
    expected_status: 200
    timeout_seconds: 45
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    migrations_dir: "./target/migrations"
  terraform:
    enabled: false
infrastructure:
  localstack:
    enabled: false
normalization:
  ignore_json_paths:
    - "$.order_id"
    - "$.created_at"
parity_score:
  min_score: 98.0
  fail_on_blocking_mismatch: true
ai:
  provider: "claude-code"
`))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}

	runID := "0194f1a2-0000-7000-8000-integration1"
	var evBuf bytes.Buffer
	em := ipc.NewEmitter(&evBuf, "validator", runID, 1)

	env, err := provisioner.Provision(ctx, provisioner.ProvisionOptions{
		BaseDir:   tmp,
		TargetDir: targetDir,
		RunID:     runID,
		Config:    cfg,
		Emitter:   em,
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}

	defer func() {
		if tdErr := env.Teardown(context.Background()); tdErr != nil {
			t.Errorf("Teardown returned error: %v", tdErr)
		}
		assertNoDockerResourcesLeft(t, runID)
	}()

	if env.LegacyURL == env.TargetURL || env.LegacyPostgresDSN == env.TargetPostgresDSN {
		t.Fatalf("twins must have distinct dynamic ports: leg=%s tgt=%s", env.LegacyURL, env.TargetURL)
	}

	norm, err := comparator.NewNormalizer(cfg.Normalization)
	if err != nil {
		t.Fatal(err)
	}
	rep := replayer.NewReplayer(cfg.Validation)

	tc := contracts.TestCase{
		ID:       "TC-001",
		Name:     "Create order parity",
		Blocking: true,
		Weight:   1.0,
		Request: contracts.HTTPRequestSpec{
			Method:  "POST",
			Path:    "/v1/orders",
			Headers: map[string]string{"Content-Type": "application/json"},
			Query:   map[string]string{},
			Body:    map[string]any{"customer_id": "cust-1"},
		},
		SideEffectProbes: contracts.SideEffectProbes{
			PostgresTables: []string{"orders"},
			SQSQueues:      []string{},
			S3Buckets:      []string{},
			DynamoDBTables: []string{},
		},
	}

	ex, err := rep.ExecuteCase(ctx, env.LegacyURL, env.TargetURL, tc)
	if err != nil {
		t.Fatalf("ExecuteCase failed: %v", err)
	}

	legPGProbe, err := comparator.NewTwinCollector(ctx, env.LegacyPostgresDSN, "", "")
	if err != nil {
		t.Fatalf("NewTwinCollector legacy failed: %v", err)
	}
	tgtPGProbe, err := comparator.NewTwinCollector(ctx, env.TargetPostgresDSN, "", "")
	if err != nil {
		t.Fatalf("NewTwinCollector target failed: %v", err)
	}
	legSnap, err := legPGProbe.Capture(ctx, tc.SideEffectProbes)
	if err != nil {
		t.Fatalf("legacy postgres probe failed: %v", err)
	}
	tgtSnap, err := tgtPGProbe.Capture(ctx, tc.SideEffectProbes)
	if err != nil {
		t.Fatalf("target postgres probe failed: %v", err)
	}
	if _, ok := legSnap.PostgresRows["orders"]; !ok {
		t.Fatal("expected orders table in legacy postgres snapshot")
	}
	if _, ok := tgtSnap.PostgresRows["orders"]; !ok {
		t.Fatal("expected orders table in target postgres snapshot")
	}
	httpDiff := norm.CompareHTTP(
		ex.Legacy.StatusCode, ex.Target.StatusCode,
		ex.Legacy.LatencyMS, ex.Target.LatencyMS,
		ex.Legacy.Headers, ex.Target.Headers,
		ex.Legacy.Body, ex.Target.Body,
		nil,
	)

	if httpDiff.Matched {
		t.Fatal("expected HTTP mismatch on $.status (CONFIRMED vs PENDING)")
	}
	if len(httpDiff.JSONDiffs) != 1 || httpDiff.JSONDiffs[0].Path != "$.status" {
		t.Fatalf("expected single $.status diff (dynamic fields ignored), got %+v", httpDiff.JSONDiffs)
	}

	report, err := comparator.BuildParityReport(
		runID, 1, "integration-sha", cfg,
		[]comparator.CaseEvaluationInput{{
			Case: tc,
			HTTP: httpDiff,
			SideEffects: contracts.SideEffectsResult{
				Postgres: contracts.PostgresSideEffect{Matched: true, TableDiffs: []contracts.PostgresTableDiff{}},
				SQS:      contracts.SQSSideEffect{Matched: true, QueueDiffs: []contracts.SQSQueueDiff{}},
				S3:       contracts.S3SideEffect{Matched: true, BucketDiffs: []contracts.S3BucketDiff{}},
				DynamoDB: contracts.DynamoDBSideEffect{Matched: true, TableDiffs: []contracts.DynamoDBTableDiff{}},
			},
		}},
		contracts.LoadMetrics{Enabled: false},
		contracts.InfraDiagnostics{LegacyLogsTail: []string{}, TargetLogsTail: []string{}},
		100,
	)
	if err != nil {
		t.Fatalf("BuildParityReport failed: %v", err)
	}
	if report.Summary.Passed || report.Status != "FAILED" || report.Summary.BlockingMismatches != 1 {
		t.Fatalf("unexpected report summary: %+v", report.Summary)
	}
}

func writePythonTwinApp(t *testing.T, dir, orderStatus, orderID string) {
	t.Helper()
	appPy := `import json
from http.server import BaseHTTPRequestHandler, HTTPServer

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/healthz":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"ok":true}')
            return
        self.send_response(404)
        self.end_headers()

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        if length > 0:
            self.rfile.read(length)
        self.send_response(201)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        payload = {
            "order_id": "` + orderID + `",
            "status": "` + orderStatus + `",
            "created_at": "2026-12-07T21:00:00Z"
        }
        self.wfile.write(json.dumps(payload).encode())

    def log_message(self, format, *args):
        return

HTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
`
	if err := os.WriteFile(filepath.Join(dir, "app.py"), []byte(appPy), 0o600); err != nil {
		t.Fatal(err)
	}
	dockerfile := `FROM python:3.12-alpine
WORKDIR /app
COPY app.py /app/app.py
EXPOSE 8080
CMD ["python3", "/app/app.py"]
`
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertNoDockerResourcesLeft(t *testing.T, runID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatalf("create docker client for cleanup assertion: %v", err)
	}
	defer cli.Close()

	f := client.Filters{}.Add("label", "mc.run_id="+runID)
	cList, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		t.Fatalf("list containers: %v", err)
	}
	if len(cList.Items) != 0 {
		t.Errorf("expected 0 remaining containers for run %s, found %d", runID, len(cList.Items))
	}

	nList, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
	if err != nil {
		t.Fatalf("list networks: %v", err)
	}
	if len(nList.Items) != 0 {
		t.Errorf("expected 0 remaining networks for run %s, found %d", runID, len(nList.Items))
	}
}
