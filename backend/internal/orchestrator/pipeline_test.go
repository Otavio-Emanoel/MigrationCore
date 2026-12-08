package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/migrationcore/migrationcore/backend/internal/healer"
	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/config"
)

func initPipelineTestRepos(t *testing.T) (string, string) {
	t.Helper()
	legacy := t.TempDir()
	target := t.TempDir()

	runGit := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, string(out))
		}
	}

	runGit(legacy, "init", "-b", "main")
	runGit(legacy, "config", "user.name", "Test")
	runGit(legacy, "config", "user.email", "test@migrationcore.local")
	_ = os.WriteFile(filepath.Join(legacy, "README.md"), []byte("legacy\n"), 0o600)
	runGit(legacy, "add", "-A")
	runGit(legacy, "commit", "-m", "legacy init")

	runGit(target, "init", "-b", "main")
	runGit(target, "config", "user.name", "Test")
	runGit(target, "config", "user.email", "test@migrationcore.local")
	_ = os.MkdirAll(filepath.Join(target, "internal", "orders"), 0o755)
	_ = os.WriteFile(filepath.Join(target, "internal", "orders", "handler.go"), []byte("package orders\n\nconst Status = \"PENDING\"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(target, "config.yaml"), []byte("schema_version: \"1.0\"\n"), 0o600)
	runGit(target, "add", "-A")
	runGit(target, "commit", "-m", "target init")

	return legacy, target
}

func setupPipelineTestEnv(t *testing.T, workerScript, validatorScript, cliScript string, maxHealing int) (*PipelineRunner, *Machine, *store.Store, string, string) {
	t.Helper()
	ctx := context.Background()

	legacyRepo, targetRepo := initPipelineTestRepos(t)
	rootDir := t.TempDir()
	binDir := t.TempDir()

	workerBin := filepath.Join(binDir, "mc-worker")
	validatorBin := filepath.Join(binDir, "mc-validator")
	cliBin := filepath.Join(binDir, "mock-cli")

	if err := os.WriteFile(workerBin, []byte(workerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validatorBin, []byte(validatorScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cliBin, []byte(cliScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(rootDir, "config.yaml")
	cfgYAML := fmt.Sprintf(`
schema_version: "1.0"
project:
  name: "pipeline-e2e-test"
legacy:
  repo_path: %q
  language: "java"
target:
  repo_path: %q
  language: "go"
parity_score:
  min_score: 98.0
  fail_on_blocking_mismatch: true
ai:
  provider: "custom"
  timeout_seconds: 15
  max_healing_attempts: %d
  heal_infra_errors: true
  custom:
    command: %q
    args: ["--work-dir", "{{work_dir}}", "--prompt", "{{prompt_file}}"]
security:
  allowed_paths: ["internal/**"]
  forbidden_paths: ["config.yaml", "validations/**", "workers/**", ".git/**", ".migrationcore/**"]
  max_files_modified: 5
  max_diff_lines: 100
  redact_secrets: true
server:
  artifacts_dir: %q
  worktrees_dir: %q
`, legacyRepo, targetRepo, maxHealing, cliBin,
		filepath.Join(rootDir, ".migrationcore", "runs"),
		filepath.Join(rootDir, ".migrationcore", "worktrees"),
	)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, cfgHash, err := config.Parse([]byte(cfgYAML))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	redactor, err := security.NewRedactor()
	if err != nil {
		t.Fatal(err)
	}
	bus := NewEventBus()
	machine := NewMachine(st, cfg, redactor, bus)

	sb := sandbox.NewManager(targetRepo, legacyRepo, cfg.Server.WorktreesDir, cfg.Security)
	runner := healer.NewCLIAdapter(cfg.AI, redactor)
	hl := healer.NewHealer(st, cfg, sb, runner, redactor)
	exec := NewCLIExecutor(workerBin, validatorBin, redactor)

	pr := NewPipelineRunner(PipelineOptions{
		Machine:    machine,
		Store:      st,
		Config:     cfg,
		ConfigPath: cfgPath,
		BaseDir:    rootDir,
		Sandbox:    sb,
		Healer:     hl,
		Runner:     runner,
		Executor:   exec,
		Redactor:   redactor,
	})

	run, err := machine.CreateRun(ctx, CreateRunInput{
		ConfigSnapshotYAML: cfgYAML,
		ConfigHash:         cfgHash,
	})
	if err != nil {
		t.Fatal(err)
	}

	return pr, machine, st, run.ID, targetRepo
}

const mockWorkerScript = `#!/usr/bin/env sh
set -eu
OUT=""
RUN_ID=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) OUT="$2"; shift 2 ;;
    --run-id) RUN_ID="$2"; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$(dirname "$OUT")"
cat > "$OUT" <<EOF
{
  "schema_version": "1.0",
  "run_id": "$RUN_ID",
  "generated_at": "2026-12-07T21:05:12Z",
  "source_contracts": {
    "http_routes": [{"method": "POST", "path": "/v1/orders", "source_origin": "both"}],
    "postgres_tables": ["orders"],
    "aws_resources": {"sqs_queues": [], "s3_buckets": [], "dynamodb_tables": []},
    "env_vars": []
  },
  "seed": {"sql_files": [], "reset_between_cases": true},
  "cases": [
    {
      "id": "TC-001",
      "name": "Create order",
      "blocking": true,
      "weight": 1.0,
      "reset_state_before": true,
      "request": {"method": "POST", "path": "/v1/orders", "headers": {}, "query": {}, "body": {}},
      "side_effect_probes": {"postgres_tables": ["orders"], "sqs_queues": [], "s3_buckets": [], "dynamodb_tables": []}
    }
  ],
  "load_scenarios": []
}
EOF
printf '{"ts":"2026-12-07T21:05:12Z","level":"info","component":"worker","event":"artifact.written","run_id":"%s","iteration":0,"data":{"path":"%s","sha256":"sha256:abc"}}\n' "$RUN_ID" "$OUT"
`

const mockValidatorScript = `#!/usr/bin/env sh
set -eu
OUT=""
RUN_ID=""
ITER="1"
TARGET_DIR=""
COMMIT_SHA="HEAD"
while [ $# -gt 0 ]; do
  case "$1" in
    --out) OUT="$2"; shift 2 ;;
    --run-id) RUN_ID="$2"; shift 2 ;;
    --iteration) ITER="$2"; shift 2 ;;
    --target-dir) TARGET_DIR="$2"; shift 2 ;;
    --commit-sha) COMMIT_SHA="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf '{"ts":"2026-12-07T21:06:00Z","level":"info","component":"validator","event":"stage.progress","run_id":"%s","iteration":%s,"data":{"stage":"http_replay","message":"replaying","percent":75}}\n' "$RUN_ID" "$ITER"

HANDLER="$TARGET_DIR/internal/orders/handler.go"
SCORE="75.0"
STATUS="FAILED"
PASSED="false"
BLOCKING="1"
CASE_PASSED="false"
EXIT_CODE="2"

if grep -q 'const Status = "CONFIRMED"' "$HANDLER"; then
  SCORE="100.0"
  STATUS="PASSED"
  PASSED="true"
  BLOCKING="0"
  CASE_PASSED="true"
  EXIT_CODE="0"
elif grep -q 'const Status = "REGRESSION"' "$HANDLER"; then
  SCORE="55.0"
  STATUS="FAILED"
  PASSED="false"
  BLOCKING="2"
  CASE_PASSED="false"
  EXIT_CODE="2"
fi

mkdir -p "$(dirname "$OUT")"
cat > "$OUT" <<EOF
{
  "schema_version": "1.0",
  "run_id": "$RUN_ID",
  "iteration": $ITER,
  "commit_sha": "$COMMIT_SHA",
  "status": "$STATUS",
  "summary": {
    "parity_score": $SCORE,
    "passed": $PASSED,
    "total_cases": 1,
    "passed_cases": $([ "$PASSED" = "true" ] && echo 1 || echo 0),
    "failed_cases": $([ "$PASSED" = "true" ] && echo 0 || echo 1),
    "blocking_mismatches": $BLOCKING,
    "duration_ms": 120
  },
  "dimensions": {
    "http": {"active": true, "configured_weight": 0.4, "effective_weight": 1.0, "raw_score": $SCORE, "weighted_contribution": $SCORE, "checks_passed": $([ "$PASSED" = "true" ] && echo 1 || echo 0), "checks_total": 1},
    "postgres": {"active": false, "configured_weight": 0.25, "effective_weight": 0, "raw_score": 0, "weighted_contribution": 0, "checks_passed": 0, "checks_total": 0},
    "sqs": {"active": false, "configured_weight": 0.15, "effective_weight": 0, "raw_score": 0, "weighted_contribution": 0, "checks_passed": 0, "checks_total": 0},
    "s3": {"active": false, "configured_weight": 0.1, "effective_weight": 0, "raw_score": 0, "weighted_contribution": 0, "checks_passed": 0, "checks_total": 0},
    "dynamodb": {"active": false, "configured_weight": 0.05, "effective_weight": 0, "raw_score": 0, "weighted_contribution": 0, "checks_passed": 0, "checks_total": 0},
    "latency": {"active": false, "configured_weight": 0.05, "effective_weight": 0, "raw_score": 0, "weighted_contribution": 0, "checks_passed": 0, "checks_total": 0}
  },
  "cases": [
    {
      "case_id": "TC-001",
      "case_name": "Create order",
      "passed": $CASE_PASSED,
      "blocking": true,
      "case_score": $SCORE,
      "http": {
        "matched": $CASE_PASSED,
        "legacy_status": 201,
        "target_status": 201,
        "legacy_latency_ms": 10.0,
        "target_latency_ms": 5.0,
        "legacy_body": {"status": "CONFIRMED"},
        "target_body": {"status": "PENDING"},
        "json_diffs": [],
        "header_diffs": [],
        "normalized_fields": []
      },
      "side_effects": {
        "postgres": {"matched": true, "table_diffs": []},
        "sqs": {"matched": true, "queue_diffs": []},
        "s3": {"matched": true, "bucket_diffs": []},
        "dynamodb": {"matched": true, "table_diffs": []}
      }
    }
  ],
  "load_metrics": {"enabled": false, "passed": true, "legacy_p50_ms": 0, "target_p50_ms": 0, "legacy_p95_ms": 0, "target_p95_ms": 0, "legacy_p99_ms": 0, "target_p99_ms": 0, "legacy_error_rate_pct": 0, "target_error_rate_pct": 0},
  "infra_diagnostics": {"tflocal_applied": false, "tflocal_resources_count": 0, "legacy_logs_tail": [], "target_logs_tail": []}
}
EOF
exit "$EXIT_CODE"
`

func TestPipelineSelfHealingSuccessEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cliScript := `#!/usr/bin/env sh
set -eu
WORK_DIR="$2"
printf 'package orders\n\nconst Status = "CONFIRMED"\n' > "$WORK_DIR/internal/orders/handler.go"
echo "fixed status to CONFIRMED"
`
	pr, _, st, runID, targetRepo := setupPipelineTestEnv(t, mockWorkerScript, mockValidatorScript, cliScript, 3)

	if err := pr.Execute(ctx, runID); err != nil {
		t.Fatalf("Pipeline Execute failed: %v", err)
	}

	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != string(StateVERIFIED) || run.BestParityScore != 100.0 || run.CurrentIteration != 2 {
		t.Fatalf("expected VERIFIED at 100.0 iter 2, got %+v", run)
	}

	// Main target repo working directory must stay completely untouched!
	rawMain, _ := os.ReadFile(filepath.Join(targetRepo, "internal", "orders", "handler.go"))
	if !strings.Contains(string(rawMain), "PENDING") {
		t.Fatalf("main target repo was mutated during healing: %s", string(rawMain))
	}

	iters, _ := st.ListIterations(ctx, runID)
	attempts, _ := st.ListHealingAttempts(ctx, runID)
	if len(iters) != 2 || len(attempts) != 1 || attempts[0].Status != "APPLIED" {
		t.Fatalf("unexpected persisted history: iters=%d attempts=%+v", len(iters), attempts)
	}
}

func TestPipelineRegressionRollbackThenSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Attempt 1 writes REGRESSION (55.0 < 75.0 -> triggers ROLLING_BACK);
	// Attempt 2 sees previous_attempts in worktree state and writes CONFIRMED (100.0 -> VERIFIED).
	cliScript := `#!/usr/bin/env sh
set -eu
WORK_DIR="$2"
PROMPT_FILE="$4"
if grep -q '"outcome": "ROLLED_BACK"' "$PROMPT_FILE"; then
  printf 'package orders\n\nconst Status = "CONFIRMED"\n' > "$WORK_DIR/internal/orders/handler.go"
else
  printf 'package orders\n\nconst Status = "REGRESSION"\n' > "$WORK_DIR/internal/orders/handler.go"
fi
`
	pr, _, st, runID, _ := setupPipelineTestEnv(t, mockWorkerScript, mockValidatorScript, cliScript, 3)

	if err := pr.Execute(ctx, runID); err != nil {
		t.Fatalf("Pipeline Execute failed: %v", err)
	}

	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != string(StateVERIFIED) || run.BestParityScore != 100.0 {
		t.Fatalf("expected VERIFIED after rollback recovery, got %+v", run)
	}

	attempts, _ := st.ListHealingAttempts(ctx, runID)
	if len(attempts) != 2 || attempts[0].Status != "ROLLED_BACK" || attempts[1].Status != "APPLIED" {
		t.Fatalf("expected attempt 1 ROLLED_BACK and attempt 2 APPLIED, got %+v", attempts)
	}
}

func TestPipelineTamperGuardExhaustionFailsAndCleansWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cliScript := `#!/usr/bin/env sh
set -eu
WORK_DIR="$2"
echo "tamper: true" > "$WORK_DIR/config.yaml"
`
	pr, _, st, runID, _ := setupPipelineTestEnv(t, mockWorkerScript, mockValidatorScript, cliScript, 2)

	if err := pr.Execute(ctx, runID); err != nil {
		t.Fatalf("Pipeline Execute returned unexpected error: %v", err)
	}

	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != string(StateFAILED) {
		t.Fatalf("expected FAILED after Tamper Guard exhausted retries, got %s", run.Status)
	}

	attempts, _ := st.ListHealingAttempts(ctx, runID)
	if len(attempts) != 2 || attempts[0].Status != "POLICY_VIOLATION" || attempts[1].Status != "POLICY_VIOLATION" {
		t.Fatalf("expected two POLICY_VIOLATION attempts, got %+v", attempts)
	}

	// Failed run must remove isolated worktree directory cleanly.
	if _, statErr := os.Stat(run.WorktreePath); !os.IsNotExist(statErr) {
		t.Errorf("expected worktree cleaned up on FAILED run, still exists: %s", run.WorktreePath)
	}
}
