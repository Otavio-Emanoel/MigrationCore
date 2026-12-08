//go:build integration

package orchestrator_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/api"
	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/healer"
	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

type dogfoodHealRunner struct {
	t *testing.T
}

func (r *dogfoodHealRunner) Preflight(context.Context) (string, error) {
	return "dogfood-deterministic-cli 1.0.0", nil
}

func (r *dogfoodHealRunner) Execute(_ context.Context, req healer.ExecuteRequest) (*healer.ExecuteResult, error) {
	if _, err := os.Stat(req.DiagnosticJSONPath); err != nil {
		return nil, fmt.Errorf("expected diagnostic payload at %s: %w", req.DiagnosticJSONPath, err)
	}
	if req.OnOutput != nil {
		req.OnOutput("stdout", "Inspecting diagnostic payload and patching internal/orders/handler.go")
	}

	handlerPath := filepath.Join(req.WorktreeDir, "internal", "orders", "handler.go")
	raw, err := os.ReadFile(handlerPath)
	if err != nil {
		return nil, fmt.Errorf("read handler.go in worktree: %w", err)
	}
	patched := string(raw)

	replacements := []struct {
		old string
		new string
	}{
		{old: "taxAmount := 0.0", new: "taxAmount := round2(subtotal * 0.10)"},
		{old: `status := "PENDING"`, new: `status := "CONFIRMED"`},
		{old: "writeJSON(w, http.StatusOK, resp)", new: "writeJSON(w, http.StatusCreated, resp)"},
		{old: "targetQueueURL := h.cfg.SQSDLQURL", new: "targetQueueURL := h.cfg.SQSQueueURL"},
	}
	for _, rep := range replacements {
		if !strings.Contains(patched, rep.old) {
			return nil, fmt.Errorf("expected divergent snippet %q in %s", rep.old, handlerPath)
		}
		patched = strings.Replace(patched, rep.old, rep.new, 1)
	}

	if err := os.WriteFile(handlerPath, []byte(patched), 0o644); err != nil {
		return nil, fmt.Errorf("write healed handler.go: %w", err)
	}
	if req.OnOutput != nil {
		req.OnOutput("stdout", "Applied parity fixes: 201 Created, 10% tax, CONFIRMED status, primary SQS queue")
	}

	return &healer.ExecuteResult{
		ExitCode:   0,
		DurationMS: 120,
		OutputTail: []string{"Patched internal/orders/handler.go cleanly"},
	}, nil
}

func TestE2EDogfoodFullPipeline(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	ws := t.TempDir()
	binDir := filepath.Join(ws, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	workerBin := filepath.Join(binDir, "mc-worker")
	validatorBin := filepath.Join(binDir, "mc-validator")
	buildGoBinary(t, filepath.Join(repoRoot, "workers"), workerBin, "./cmd/mc-worker")
	buildGoBinary(t, filepath.Join(repoRoot, "validations"), validatorBin, "./cmd/mc-validator")

	copyTree(t, filepath.Join(repoRoot, "examples", "orders-legacy"), filepath.Join(ws, "orders-legacy"))
	copyTree(t, filepath.Join(repoRoot, "examples", "orders-target"), filepath.Join(ws, "orders-target"))
	copyTree(t, filepath.Join(repoRoot, "examples", "shared"), filepath.Join(ws, "shared"))

	initGitRepo(t, filepath.Join(ws, "orders-legacy"), "initial legacy")
	targetDir := filepath.Join(ws, "orders-target")
	initGitRepo(t, targetDir, "initial target baseline")
	targetBaseSHA := strings.TrimSpace(runGitE2E(t, targetDir, "rev-parse", "HEAD"))

	cfgPath := filepath.Join(ws, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(buildDogfoodConfigYAML(ws)), 0o644); err != nil {
		t.Fatalf("write e2e config.yaml: %v", err)
	}

	cfg, cfgRaw, cfgHash, err := config.Load(cfgPath, config.WithFilesystemCheck(ws))
	if err != nil {
		t.Fatalf("load e2e config: %v", err)
	}

	st, err := store.Open(context.Background(), filepath.Join(ws, ".migrationcore", "state.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	redactor, err := security.NewRedactor(security.WithEnabled(true))
	if err != nil {
		t.Fatalf("new redactor: %v", err)
	}
	machine := orchestrator.NewMachine(st, cfg, redactor, orchestrator.NewEventBus())

	srv := api.NewServer(api.ServerOptions{
		Store:           st,
		Config:          cfg,
		ConfigRaw:       cfgRaw,
		ConfigHash:      cfgHash,
		ConfigPath:      cfgPath,
		BaseDir:         ws,
		Machine:         machine,
		Redactor:        redactor,
		WorkerBinary:    workerBin,
		ValidatorBinary: validatorBin,
		RunnerFactory: func(c *config.Config, m *orchestrator.Machine, r *security.Redactor) api.RunExecutor {
			return orchestrator.NewPipelineRunner(orchestrator.PipelineOptions{
				Machine:    m,
				Store:      st,
				Config:     c,
				ConfigPath: cfgPath,
				BaseDir:    ws,
				Runner:     &dogfoodHealRunner{t: t},
				Executor:   orchestrator.NewCLIExecutor(workerBin, validatorBin, r),
				Redactor:   r,
			})
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		assertNoManagedDockerResources(t)
	})

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// 1. Trigger run via REST API
	resp, err := http.Post(httpSrv.URL+"/api/v1/runs", "application/json", strings.NewReader(`{"trigger":"ci"}`))
	if err != nil {
		t.Fatalf("POST /api/v1/runs: %v", err)
	}
	rawCreated, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/runs = %d (%s)", resp.StatusCode, string(rawCreated))
	}

	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawCreated, &created); err != nil || created.ID == "" {
		t.Fatalf("decode created run response: %v (%s)", err, string(rawCreated))
	}
	runID := created.ID

	// 2. Subscribe to SSE stream and wait for run.finished
	sseEvents, rawSSELog := consumeRunSSEUntilFinished(t, httpSrv.URL+"/api/v1/runs/"+runID+"/events", 10*time.Minute)
	var diagRun map[string]any
	getJSON(t, httpSrv.URL+"/api/v1/runs/"+runID, &diagRun)
	if !hasEvent(sseEvents, "iteration.scored") {
		t.Fatalf("expected SSE event \"iteration.scored\"; captured=%v\nrun=%+v\nsseLog:\n%s", sseEvents, diagRun, rawSSELog)
	}
	assertEventPresent(t, sseEvents, "run.state_changed")
	assertEventPresent(t, sseEvents, "healing.started")
	assertEventPresent(t, sseEvents, "healing.completed")
	assertEventPresent(t, sseEvents, "run.finished")

	// 3. Verify Run Detail reached VERIFIED with 2 iterations and 100% parity
	var runDetail struct {
		Status          string  `json:"status"`
		TargetBaseSHA   string  `json:"target_base_sha"`
		TargetBestSHA   string  `json:"target_best_sha"`
		BestParityScore float64 `json:"best_parity_score"`
		Iterations      []struct {
			IterationNumber    int     `json:"iteration_number"`
			Status             string  `json:"status"`
			ParityScore        float64 `json:"parity_score"`
			BlockingMismatches int     `json:"blocking_mismatches"`
		} `json:"iterations"`
	}
	getJSON(t, httpSrv.URL+"/api/v1/runs/"+runID, &runDetail)
	if runDetail.Status != "VERIFIED" {
		t.Fatalf("final run status = %q, want VERIFIED", runDetail.Status)
	}
	if len(runDetail.Iterations) != 2 {
		t.Fatalf("expected 2 iterations, got %d (%+v)", len(runDetail.Iterations), runDetail.Iterations)
	}
	if runDetail.BestParityScore != 100.0 {
		t.Fatalf("best_parity_score = %v, want 100.0", runDetail.BestParityScore)
	}

	// 4. Verify Iteration 1 detected intentional divergences across HTTP, Postgres, S3, DynamoDB, SQS/DLQ
	var iter1 contracts.ParityReport
	getJSON(t, httpSrv.URL+"/api/v1/runs/"+runID+"/iterations/1/report", &iter1)
	if iter1.Status != "FAILED" || iter1.Summary.ParityScore >= 100.0 || iter1.Summary.BlockingMismatches == 0 {
		t.Fatalf("expected iteration 1 to fail parity check, got summary=%+v", iter1.Summary)
	}
	if !iter1.InfraDiagnostics.TFLocalApplied || iter1.InfraDiagnostics.TFLocalResourcesCount < 4 {
		t.Fatalf("expected Terraform to provision >=4 AWS resources, got %+v", iter1.InfraDiagnostics)
	}
	tcCreate := findCaseByNameContains(t, iter1.Cases, "POST /v1/orders parity check")
	if tcCreate.Passed || tcCreate.HTTP.LegacyStatus != 201 || tcCreate.HTTP.TargetStatus != 200 {
		t.Fatalf("expected %s iter 1 to catch 201 vs 200 mismatch, got %+v", tcCreate.CaseID, tcCreate.HTTP)
	}
	if tcCreate.SideEffects.Postgres.Matched {
		t.Fatalf("expected %s iter 1 PostgreSQL mismatch (CONFIRMED vs PENDING)", tcCreate.CaseID)
	}
	if tcCreate.SideEffects.SQS.Matched || len(tcCreate.SideEffects.SQS.QueueDiffs) == 0 || tcCreate.SideEffects.SQS.QueueDiffs[0].TargetDLQCount == 0 {
		t.Fatalf("expected %s iter 1 SQS DLQ divergence, got %+v", tcCreate.CaseID, tcCreate.SideEffects.SQS)
	}

	// 5. Verify Healing Timeline shows APPLIED attempt #1
	var healingResp struct {
		Attempts []struct {
			AttemptNumber int      `json:"attempt_number"`
			Status        string   `json:"status"`
			FilesModified []string `json:"files_modified"`
			PatchDiff     string   `json:"patch_diff"`
		} `json:"attempts"`
	}
	getJSON(t, httpSrv.URL+"/api/v1/runs/"+runID+"/healing", &healingResp)
	if len(healingResp.Attempts) != 1 || healingResp.Attempts[0].Status != "APPLIED" {
		t.Fatalf("unexpected healing attempts: %+v", healingResp.Attempts)
	}
	if !strings.Contains(healingResp.Attempts[0].PatchDiff, "http.StatusCreated") {
		t.Fatalf("expected patch diff to fix StatusCreated, got:\n%s", healingResp.Attempts[0].PatchDiff)
	}

	// 6. Verify Iteration 2 reached 100% Parity Score across every active dimension
	var iter2 contracts.ParityReport
	getJSON(t, httpSrv.URL+"/api/v1/runs/"+runID+"/iterations/2/report", &iter2)
	if iter2.Status != "PASSED" || iter2.Summary.ParityScore != 100.0 || iter2.Summary.BlockingMismatches != 0 {
		t.Fatalf("expected iteration 2 PASSED with 100.0 parity, got status=%s summary=%+v", iter2.Status, iter2.Summary)
	}
	for _, dimName := range []string{"http", "postgres", "sqs", "s3", "dynamodb"} {
		d := iter2.Dimensions[dimName]
		if !d.Active || d.RawScore != 100.0 {
			t.Fatalf("expected active dimension %s raw_score=100.0 in iter 2, got %+v", dimName, d)
		}
	}

	// 7. Export clean branch without touching main and clean up worktree
	branchResp, err := http.Post(
		httpSrv.URL+"/api/v1/runs/"+runID+"/export-patch",
		"application/json",
		strings.NewReader(`{"mode":"create_branch","branch_name":"migrationcore/dogfood-fix"}`),
	)
	if err != nil {
		t.Fatalf("export-patch: %v", err)
	}
	rawBranch, _ := io.ReadAll(branchResp.Body)
	_ = branchResp.Body.Close()
	if branchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /export-patch = %d (%s)", branchResp.StatusCode, string(rawBranch))
	}

	exportedSHA := strings.TrimSpace(runGitE2E(t, targetDir, "rev-parse", "migrationcore/dogfood-fix"))
	currentMainSHA := strings.TrimSpace(runGitE2E(t, targetDir, "rev-parse", "HEAD"))
	if exportedSHA != runDetail.TargetBestSHA || currentMainSHA != targetBaseSHA {
		t.Fatalf("branch SHAs mismatch: exported=%s best=%s main=%s base=%s",
			exportedSHA, runDetail.TargetBestSHA, currentMainSHA, targetBaseSHA)
	}

	delReq, _ := http.NewRequest(http.MethodDelete, httpSrv.URL+"/api/v1/runs/"+runID+"/worktree", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /worktree: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /worktree = %d, want 200", delResp.StatusCode)
	}
}

func buildGoBinary(t *testing.T, modDir, outPath, pkg string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", outPath, pkg)
	cmd.Dir = modDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build %s in %s: %v\n%s", pkg, modDir, err, string(out))
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == ".terraform" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copyTree %s -> %s: %v", src, dst, err)
	}
}

func initGitRepo(t *testing.T, dir, msg string) {
	t.Helper()
	runGitE2E(t, dir, "init", "-b", "main")
	runGitE2E(t, dir, "config", "user.name", "E2E Test")
	runGitE2E(t, dir, "config", "user.email", "e2e@migrationcore.local")
	runGitE2E(t, dir, "add", "-A")
	runGitE2E(t, dir, "commit", "-m", msg)
}

func runGitE2E(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return string(out)
}

func consumeRunSSEUntilFinished(t *testing.T, url string, timeout time.Duration) ([]string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE %s: %v", url, err)
	}
	defer resp.Body.Close()

	var events []string
	var raw strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		raw.WriteString(line)
		raw.WriteByte('\n')
		if strings.HasPrefix(line, "event: ") {
			evName := strings.TrimPrefix(line, "event: ")
			events = append(events, evName)
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() != nil {
		t.Fatalf("SSE timed out after %v: events=%v\n%s", timeout, events, raw.String())
	}
	return events, raw.String()
}

func hasEvent(events []string, target string) bool {
	for _, ev := range events {
		if ev == target {
			return true
		}
	}
	return false
}

func assertEventPresent(t *testing.T, events []string, target string) {
	t.Helper()
	for _, ev := range events {
		if ev == target {
			return
		}
	}
	t.Fatalf("expected SSE event %q; captured events=%v", target, events)
}

func findCaseByNameContains(t *testing.T, cases []contracts.CaseParityResult, substr string) contracts.CaseParityResult {
	t.Helper()
	for _, c := range cases {
		if strings.Contains(c.CaseName, substr) {
			return c
		}
	}
	t.Fatalf("case containing %q not found in report (%+v)", substr, cases)
	return contracts.CaseParityResult{}
}

func getJSON(t *testing.T, url string, dst any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d (%s)", url, resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, dst); err != nil {
		t.Fatalf("decode %s: %v (%s)", url, err, string(body))
	}
}

func assertNoManagedDockerResources(t *testing.T) {
	t.Helper()
	cOut, err := exec.Command("docker", "ps", "-aq", "--filter", "label=mc.managed=true").CombinedOutput()
	if err != nil {
		t.Fatalf("docker ps check failed: %v (%s)", err, string(cOut))
	}
	if strings.TrimSpace(string(cOut)) != "" {
		t.Errorf("leaked mc.managed containers found:\n%s", string(cOut))
	}
	nOut, err := exec.Command("docker", "network", "ls", "-q", "--filter", "label=mc.managed=true").CombinedOutput()
	if err != nil {
		t.Fatalf("docker network ls check failed: %v (%s)", err, string(nOut))
	}
	if strings.TrimSpace(string(nOut)) != "" {
		t.Errorf("leaked mc.managed networks found:\n%s", string(nOut))
	}
}

func buildDogfoodConfigYAML(ws string) string {
	var b strings.Builder
	b.WriteString(`schema_version: "1.0"
project:
  name: "orders-dogfood-e2e"
  description: "Automated full-stack E2E dogfooding validation"
legacy:
  repo_path: "./orders-legacy"
  language: "typescript"
  framework: "express"
  build_mode: "dockerfile"
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  healthcheck:
    path: "/healthz"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 60
  env:
    NODE_ENV: "test"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "DATABASE_URL"
    migrations_dir: "./orders-legacy/db/migrations"
target:
  repo_path: "./orders-target"
  language: "go"
  framework: "net/http"
  build_mode: "dockerfile"
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  compile_gate_command: "go test ./..."
  healthcheck:
    path: "/healthz"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 60
  env:
    APP_ENV: "localstack"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "DATABASE_URL"
    migrations_dir: "./orders-target/migrations"
  terraform:
    enabled: true
    dir: "./orders-target/infra/terraform"
    var_files:
      - "localstack.tfvars"
    env_output_mapping:
      orders_queue_url: "SQS_ORDERS_QUEUE_URL"
      orders_dlq_url: "SQS_ORDERS_DLQ_URL"
      invoices_bucket_name: "S3_INVOICES_BUCKET"
      orders_audit_table: "DYNAMODB_AUDIT_TABLE"
discovery:
  strategy: "hybrid"
  openapi_path: "./orders-legacy/openapi.yaml"
  include_paths:
    - "src/**"
    - "internal/**"
    - "cmd/**"
  exclude_paths:
    - "**/vendor/**"
    - "**/node_modules/**"
    - "**/*_test.go"
  max_cases_per_endpoint: 5
  generate_negative_cases: true
infrastructure:
  docker_network_prefix: "mc"
  container_limits:
    memory_mb: 1024
    cpus: 1.5
    pids_limit: 256
  localstack:
    enabled: true
    image: "localstack/localstack:3.8"
    services:
      - "sqs"
      - "s3"
      - "dynamodb"
    region: "us-east-1"
    startup_timeout_seconds: 90
validation:
  parallel_workers: 4
  request_timeout_ms: 5000
  global_timeout_seconds: 480
  seed_sql:
    - "./shared/seed_orders.sql"
  reset_between_cases: true
  side_effect_settle_ms: 300
  load_profile:
    enabled: false
normalization:
  ignore_json_paths:
    - "$.id"
    - "$.order_id"
    - "$.created_at"
    - "$.updated_at"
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
ai:
  provider: "claude-code"
  model: "sonnet"
  timeout_seconds: 120
  max_healing_attempts: 2
  heal_infra_errors: true
security:
  allowed_paths:
    - "cmd/**"
    - "internal/**"
    - "pkg/**"
    - "migrations/**"
    - "infra/terraform/**"
    - "go.mod"
    - "go.sum"
    - "Dockerfile"
  forbidden_paths:
    - "config.yaml"
    - "workers/**"
    - "validations/**"
    - ".migrationcore/**"
    - ".git/**"
  max_files_modified: 12
  max_diff_lines: 450
  redact_secrets: true
server:
  host: "127.0.0.1"
  port: 8080
  sqlite_path: ".migrationcore/state.db"
  artifacts_dir: ".migrationcore/runs"
  worktrees_dir: ".migrationcore/worktrees"
  retention_max_runs: 30
`)
	_ = ws
	return b.String()
}
