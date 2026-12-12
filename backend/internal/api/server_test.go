package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

const testConfigTemplate = `schema_version: "1.0"
project:
  name: "orders-migration-test"
  description: "API unit test fixture"
legacy:
  repo_path: "./legacy"
  language: "java"
  framework: "spring-boot"
  internal_port: 8080
  database:
    engine: "postgres"
    db_name: "orders_db"
    user: "orders_user"
    password: "super-secret-legacy-password"
target:
  repo_path: "./target"
  language: "go"
  framework: "chi"
  internal_port: 8080
  database:
    engine: "postgres"
    db_name: "orders_db"
    user: "orders_user"
    password: "super-secret-target-password"
  terraform:
    enabled: false
ai:
  provider: "claude-code"
  model: "sonnet"
  max_healing_attempts: 3
server:
  host: "127.0.0.1"
  port: 8080
  cors_allowed_origins:
    - "http://localhost:3000"
  sqlite_path: ":memory:"
  artifacts_dir: "./artifacts"
  worktrees_dir: "./worktrees"
`

type fakeExecutor struct {
	mu      sync.Mutex
	started chan string
	fn      func(ctx context.Context, runID string) error
}

func (f *fakeExecutor) Execute(ctx context.Context, runID string) error {
	if f.started != nil {
		select {
		case f.started <- runID:
		default:
		}
	}
	if f.fn != nil {
		return f.fn(ctx, runID)
	}
	return nil
}

func setupTestServer(t *testing.T, optsModifier func(*ServerOptions)) (*Server, *store.Store, string) {
	t.Helper()
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(testConfigTemplate), 0o644); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "legacy"), 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "target"), 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	cfg, cfgRaw, cfgHash, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	st, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	redactor, err := security.NewRedactor(security.WithEnabled(true))
	if err != nil {
		t.Fatalf("new redactor: %v", err)
	}
	machine := orchestrator.NewMachine(st, cfg, redactor, orchestrator.NewEventBus())

	opts := ServerOptions{
		Store:      st,
		Config:     cfg,
		ConfigRaw:  cfgRaw,
		ConfigHash: cfgHash,
		ConfigPath: cfgPath,
		BaseDir:    tmp,
		Machine:    machine,
		Redactor:   redactor,
		Version:    "0.1.0-test",
		PreflightFunc: func(context.Context) PreflightReport {
			return PreflightReport{
				Ready:     true,
				CheckedAt: time.Now().UTC(),
				Checks: []PreflightCheck{
					{Name: "docker_daemon", OK: true, Version: "29.9.3", Detail: "ok"},
				},
			}
		},
		RunnerFactory: func(*config.Config, *orchestrator.Machine, *security.Redactor) RunExecutor {
			return &fakeExecutor{}
		},
	}
	if optsModifier != nil {
		optsModifier(&opts)
	}

	srv := NewServer(opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, st, tmp
}

func TestHealthPreflightAndStrictCORS(t *testing.T) {
	srv, _, _ := setupTestServer(t, nil)
	handler := srv.Handler()

	// Health
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health["status"] != "ok" || health["sqlite"] != "connected" {
		t.Fatalf("unexpected health response: %+v", health)
	}

	// Preflight
	req = httptest.NewRequest(http.MethodGet, "/api/v1/preflight", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /preflight = %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Fatalf("CORS allow origin = %q, want http://localhost:3000", got)
	}

	// Blocked Origin OPTIONS preflight -> 403 problem+json and no Allow-Origin header
	req = httptest.NewRequest(http.MethodOptions, "/api/v1/runs", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("blocked CORS OPTIONS = %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected Access-Control-Allow-Origin for evil origin: %q", got)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected RFC 7807 problem+json Content-Type, got %q", rec.Header().Get("Content-Type"))
	}
}

func TestConfigGetRedactionAndPutAtomicReload(t *testing.T) {
	srv, _, tmp := setupTestServer(t, nil)
	handler := srv.Handler()

	// GET /config masks DB passwords
	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /config = %d (%s)", rec.Code, rec.Body.String())
	}
	var cfgResp struct {
		ConfigHash string         `json:"config_hash"`
		RawYAML    string         `json:"raw_yaml"`
		Parsed     map[string]any `json:"parsed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	if strings.Contains(cfgResp.RawYAML, "super-secret-legacy-password") || strings.Contains(cfgResp.RawYAML, "super-secret-target-password") {
		t.Fatalf("secret leaked in GET /config raw_yaml:\n%s", cfgResp.RawYAML)
	}
	if !strings.Contains(cfgResp.RawYAML, redactedSecretMarker) {
		t.Fatalf("expected %s marker in GET /config", redactedSecretMarker)
	}

	// PUT invalid YAML -> 400 application/problem+json
	badBody, _ := json.Marshal(map[string]string{"raw_yaml": "schema_version: \"9.9\"\n"})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(badBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid config = %d, want 400", rec.Code)
	}

	// PUT valid edited YAML preserving [REDACTED:SECRET] restores real password on disk
	updatedYAML := strings.Replace(cfgResp.RawYAML, `model: "sonnet"`, `model: "opus"`, 1)
	if updatedYAML == cfgResp.RawYAML {
		updatedYAML = strings.Replace(cfgResp.RawYAML, `model: sonnet`, `model: opus`, 1)
	}
	goodBody, _ := json.Marshal(map[string]string{"raw_yaml": updatedYAML})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(goodBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid config = %d (%s)", rec.Code, rec.Body.String())
	}

	diskBytes, err := os.ReadFile(filepath.Join(tmp, "config.yaml"))
	if err != nil {
		t.Fatalf("read disk config: %v", err)
	}
	if !strings.Contains(string(diskBytes), "super-secret-target-password") {
		t.Fatalf("expected PUT /config to restore real password on disk, got:\n%s", string(diskBytes))
	}
	if !strings.Contains(string(diskBytes), "opus") {
		t.Fatalf("expected updated model 'opus' on disk, got:\n%s", string(diskBytes))
	}
}

func TestRunLifecycleCancelAndConflict(t *testing.T) {
	startedCh := make(chan string, 1)
	cancelledCh := make(chan struct{}, 1)

	srv, _, _ := setupTestServer(t, func(opts *ServerOptions) {
		opts.RunnerFactory = func(_ *config.Config, m *orchestrator.Machine, _ *security.Redactor) RunExecutor {
			return &fakeExecutor{
				started: startedCh,
				fn: func(ctx context.Context, runID string) error {
					_, _ = m.Transition(ctx, runID, orchestrator.StatePREFLIGHT, orchestrator.TransitionOptions{Reason: "started"})
					<-ctx.Done()
					close(cancelledCh)
					return nil
				},
			}
		}
	})
	handler := srv.Handler()

	// Create run -> 201
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader(`{"trigger":"ui"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /runs = %d (%s)", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created run: %v", err)
	}
	runID, _ := created["id"].(string)
	if runID == "" {
		t.Fatalf("missing created run id")
	}

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async runner start")
	}

	// Second concurrent run -> 409 Conflict
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runs", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("concurrent POST /runs = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}

	// List runs -> includes run
	req = httptest.NewRequest(http.MethodGet, "/api/v1/runs?limit=10&offset=0", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs = %d", rec.Code)
	}
	var listed struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0]["id"] != runID {
		t.Fatalf("unexpected GET /runs output: %+v", listed)
	}

	// Cancel run -> 202 and cancels runner context
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+runID+"/cancel", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /cancel = %d (%s)", rec.Code, rec.Body.String())
	}
	select {
	case <-cancelledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected run cancellation to cancel goroutine context")
	}

	// Cancel again after terminal -> 409
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+runID+"/cancel", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second POST /cancel = %d, want 409", rec.Code)
	}

	// Get run detail shows CANCELLED + transitions
	req = httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID, nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs/{id} = %d", rec.Code)
	}
	var detail map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail["status"] != "CANCELLED" {
		t.Fatalf("detail status = %v, want CANCELLED", detail["status"])
	}
}

func TestPlanReportFilterAndHealingEndpoints(t *testing.T) {
	srv, st, tmp := setupTestServer(t, nil)
	handler := srv.Handler()
	ctx := context.Background()

	runID := "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b"
	artifactsDir := filepath.Join(tmp, "artifacts", runID)
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		t.Fatalf("mkdir artifacts: %v", err)
	}

	planPath := filepath.Join(artifactsDir, "test-plan.json")
	plan := contracts.TestPlan{
		SchemaVersion: "1.0",
		RunID:         runID,
		GeneratedAt:   time.Now().UTC(),
		SourceContracts: contracts.SourceContracts{
			HTTPRoutes:     []contracts.HTTPRoute{{Method: "POST", Path: "/v1/orders", SourceOrigin: "openapi"}},
			PostgresTables: []string{"orders"},
			AWSResources:   contracts.AWSResources{SQSQueues: []string{}, S3Buckets: []string{}, DynamoDBTables: []string{}},
			EnvVars:        []string{},
		},
		Seed: contracts.SeedConfig{SQLFiles: []string{}},
		Cases: []contracts.TestCase{
			{
				ID: "TC-001", Name: "Create order", Blocking: true, Weight: 1.0,
				Request:          contracts.HTTPRequestSpec{Method: "POST", Path: "/v1/orders", Headers: map[string]string{}, Query: map[string]string{}},
				SideEffectProbes: contracts.SideEffectProbes{PostgresTables: []string{"orders"}, SQSQueues: []string{}, S3Buckets: []string{}, DynamoDBTables: []string{}},
			},
			{
				ID: "TC-002", Name: "Invalid payload", Blocking: true, Weight: 1.0,
				Request:          contracts.HTTPRequestSpec{Method: "POST", Path: "/v1/orders", Headers: map[string]string{}, Query: map[string]string{}},
				SideEffectProbes: contracts.SideEffectProbes{PostgresTables: []string{}, SQSQueues: []string{}, S3Buckets: []string{}, DynamoDBTables: []string{}},
			},
		},
		LoadScenarios: []contracts.LoadScenario{},
	}
	if _, err := contracts.WriteAtomicJSON(planPath, plan); err != nil {
		t.Fatalf("write plan: %v", err)
	}

	reportPath := filepath.Join(artifactsDir, "parity-report-iter-1.json")
	report := contracts.ParityReport{
		SchemaVersion: "1.0",
		RunID:         runID,
		Iteration:     1,
		CommitSHA:     "aaaa1111",
		Status:        "FAILED",
		Summary: contracts.ParitySummary{
			ParityScore: 50.0, Passed: false, TotalCases: 2, PassedCases: 1, FailedCases: 1, BlockingMismatches: 1, DurationMS: 1200,
		},
		Dimensions: map[string]contracts.DimensionScore{
			"http":     {Active: true, ConfiguredWeight: 0.4, EffectiveWeight: 0.5, RawScore: 50, WeightedContribution: 25, ChecksPassed: 1, ChecksTotal: 2},
			"postgres": {Active: true, ConfiguredWeight: 0.25, EffectiveWeight: 0.5, RawScore: 100, WeightedContribution: 50, ChecksPassed: 1, ChecksTotal: 1},
			"sqs":      {Active: false},
			"s3":       {Active: false},
			"dynamodb": {Active: false},
			"latency":  {Active: false},
		},
		Cases: []contracts.CaseParityResult{
			{
				CaseID: "TC-001", CaseName: "Create order", Passed: false, Blocking: true, CaseScore: 50.0,
				HTTP: contracts.HTTPDiffResult{Matched: false, LegacyStatus: 201, TargetStatus: 500},
			},
			{
				CaseID: "TC-002", CaseName: "Invalid payload", Passed: true, Blocking: true, CaseScore: 100.0,
				HTTP: contracts.HTTPDiffResult{Matched: true, LegacyStatus: 422, TargetStatus: 422},
			},
		},
		InfraDiagnostics: contracts.InfraDiagnostics{LegacyLogsTail: []string{}, TargetLogsTail: []string{}},
	}
	if _, err := contracts.WriteAtomicJSON(reportPath, report); err != nil {
		t.Fatalf("write report: %v", err)
	}

	patchPath := filepath.Join(artifactsDir, "heal-attempt-1.patch")
	if err := os.WriteFile(patchPath, []byte("diff --git a/main.go b/main.go\n+Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.sig\n"), 0o644); err != nil {
		t.Fatalf("write patch: %v", err)
	}

	now := time.Now().UTC()
	if err := st.CreateRun(ctx, store.Run{
		ID: runID, ProjectName: "orders-migration-test", Status: "VERIFIED", ConfigHash: "sha256:x",
		ConfigSnapshotYAML: "schema_version: \"1.0\"", LegacyPath: "./legacy", TargetPath: "./target",
		TargetBaseSHA: "aaaa1111", TargetBestSHA: "bbbb2222", TargetCurrentSHA: "bbbb2222",
		TestPlanPath: planPath, BestParityScore: 100, CurrentParityScore: 100, CurrentIteration: 1,
		MaxHealingAttempts: 3, CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, err := st.CreateIterationWithCases(ctx, store.Iteration{
		RunID: runID, IterationNumber: 1, CommitSHA: "aaaa1111", Status: "FAILED", ParityScore: 50.0,
		TotalCases: 2, PassedCases: 1, FailedCases: 1, BlockingMismatches: 1, ReportPath: reportPath, DurationMS: 1200, CreatedAt: now,
	}, nil); err != nil {
		t.Fatalf("create iter: %v", err)
	}
	if _, err := st.CreateHealingAttempt(ctx, store.HealingAttempt{
		RunID: runID, IterationNumber: 1, AttemptNumber: 1, Provider: "claude-code", Model: "sonnet",
		BaseCommitSHA: "aaaa1111", ResultingCommitSHA: "bbbb2222", Status: "APPLIED",
		PatchDiffPath: patchPath, FilesModifiedJSON: `["main.go"]`, LinesAdded: 1, LinesRemoved: 0,
		DurationMS: 420, CreatedAt: now, FinishedAt: &now,
	}); err != nil {
		t.Fatalf("create healing: %v", err)
	}

	// GET /plan
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/plan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plan = %d (%s)", rec.Code, rec.Body.String())
	}

	// GET /report with ?only_failed=true
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/iterations/1/report?only_failed=true", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /report = %d (%s)", rec.Code, rec.Body.String())
	}
	var filtered contracts.ParityReport
	_ = json.Unmarshal(rec.Body.Bytes(), &filtered)
	if len(filtered.Cases) != 1 || filtered.Cases[0].CaseID != "TC-001" {
		t.Fatalf("expected only TC-001 when only_failed=true, got %+v", filtered.Cases)
	}

	// GET /healing redacts JWT inside patch diff and returns null rollback_reason when APPLIED
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/healing", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healing = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "eyJhbGciOiJIUzI1NiJ9") || !strings.Contains(body, "[REDACTED:JWT]") {
		t.Fatalf("expected JWT redaction in GET /healing, got: %s", body)
	}
}

func TestSSEReplayLiveAndCleanClose(t *testing.T) {
	srv, st, _ := setupTestServer(t, func(opts *ServerOptions) {
		opts.SSEKeepalive = 40 * time.Millisecond
	})
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	run, err := srv.machine.CreateRun(context.Background(), orchestrator.CreateRunInput{
		ConfigSnapshotYAML: "schema_version: \"1.0\"",
		ConfigHash:         "sha256:test",
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}

	// Transition IDLE -> PREFLIGHT before SSE connects (creates seq 2)
	tr, err := srv.machine.Transition(context.Background(), run.ID, orchestrator.StatePREFLIGHT, orchestrator.TransitionOptions{Reason: "init"})
	if err != nil {
		t.Fatalf("transition: %v", err)
	}

	// Connect with Last-Event-ID: 1 so seq 1 is skipped and seq 2 (state_changed) is replayed.
	req, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/api/v1/runs/"+run.ID+"/events", nil)
	req.Header.Set("Last-Event-ID", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("SSE Content-Type = %q", ct)
	}

	// Emit a live stage.progress event, allow one ping keepalive, then finish run cleanly.
	go func() {
		time.Sleep(60 * time.Millisecond)
		now := time.Now().UTC()
		seq, _ := st.AppendEvent(context.Background(), store.RunEvent{
			RunID: run.ID, IterationNumber: 1, EventType: "stage.progress", Level: "info",
			PayloadJSON: `{"stage":"http_replay","percent":50}`, CreatedAt: now,
		})
		srv.machine.Bus().Publish(orchestrator.Event{
			Seq: seq, RunID: run.ID, Iteration: 1, Type: "stage.progress", Level: "info",
			Payload: `{"stage":"http_replay","percent":50}`, CreatedAt: now,
		})
		time.Sleep(30 * time.Millisecond)
		_, _ = srv.machine.Transition(context.Background(), run.ID, orchestrator.StateFAILED, orchestrator.TransitionOptions{
			Reason: "done_test", ErrorCode: "TEST_END", ErrorMessage: "end",
		})
	}()

	var raw strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		raw.WriteString(sc.Text())
		raw.WriteByte('\n')
	}
	streamText := raw.String()

	if strings.Contains(streamText, "event: run.created") {
		t.Fatalf("did not expect replayed seq=1 run.created when Last-Event-ID=1:\n%s", streamText)
	}
	if !strings.Contains(streamText, "event: run.state_changed") || !strings.Contains(streamText, "event: stage.progress") || !strings.Contains(streamText, "event: run.finished") {
		t.Fatalf("missing expected SSE events:\n%s", streamText)
	}
	if strings.Contains(streamText, "id: 1\n") {
		t.Fatalf("unexpected id: 1 in stream:\n%s", streamText)
	}
	if !strings.Contains(streamText, ": ping") {
		t.Fatalf("expected keepalive ': ping' frame in stream:\n%s", streamText)
	}
	_ = tr
}

func TestExportPatchBranchAndDeleteWorktree(t *testing.T) {
	srv, st, tmp := setupTestServer(t, nil)
	handler := srv.Handler()
	ctx := context.Background()

	targetRepo := filepath.Join(tmp, "target")
	runGitCmd(t, targetRepo, "init", "-b", "main")
	runGitCmd(t, targetRepo, "config", "user.name", "Test")
	runGitCmd(t, targetRepo, "config", "user.email", "test@migrationcore.local")
	if err := os.WriteFile(filepath.Join(targetRepo, "app.go"), []byte("package main\nfunc v() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, targetRepo, "add", "app.go")
	runGitCmd(t, targetRepo, "commit", "-m", "initial")
	baseSHA := strings.TrimSpace(runGitCmd(t, targetRepo, "rev-parse", "HEAD"))

	runID := "0194f1a2-9999-7000-8000-000000000001"
	sb := sandbox.NewManager(targetRepo, filepath.Join(tmp, "legacy"), filepath.Join(tmp, "worktrees"), config.SecurityConfig{})
	wt, err := sb.CreateWorktree(ctx, runID, baseSHA)
	if err != nil {
		t.Fatalf("create worktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "app.go"), []byte("package main\nfunc v() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bestSHA, err := sb.CommitCheckpoint(ctx, wt, 1)
	if err != nil {
		t.Fatalf("commit checkpoint: %v", err)
	}

	now := time.Now().UTC()
	if err := st.CreateRun(ctx, store.Run{
		ID: runID, ProjectName: "orders-migration-test", Status: "VERIFIED", ConfigHash: "sha256:x",
		ConfigSnapshotYAML: "schema_version: \"1.0\"", LegacyPath: "./legacy", TargetPath: "./target",
		WorktreePath: wt.Path, TargetBaseSHA: baseSHA, TargetBestSHA: bestSHA, TargetCurrentSHA: bestSHA,
		BestParityScore: 100, CurrentParityScore: 100, CurrentIteration: 1, MaxHealingAttempts: 3,
		CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}

	// Download patch
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+runID+"/export-patch", strings.NewReader(`{"mode":"download_patch"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export download_patch = %d (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/x-diff") {
		t.Fatalf("patch Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "+func v() int { return 2 }") {
		t.Fatalf("unexpected patch diff:\n%s", rec.Body.String())
	}

	// Create branch
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+runID+"/export-patch",
		strings.NewReader(`{"mode":"create_branch","branch_name":"migrationcore/fix-v2"}`))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export create_branch = %d (%s)", rec.Code, rec.Body.String())
	}
	var branchResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &branchResp)
	if branchResp["branch_name"] != "migrationcore/fix-v2" || branchResp["exported_commit_sha"] != bestSHA {
		t.Fatalf("unexpected branch response: %+v", branchResp)
	}
	gotBranchSHA := strings.TrimSpace(runGitCmd(t, targetRepo, "rev-parse", "migrationcore/fix-v2"))
	if gotBranchSHA != bestSHA {
		t.Fatalf("branch points to %s, want %s", gotBranchSHA, bestSHA)
	}

	// Delete worktree
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/runs/"+runID+"/worktree", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /worktree = %d (%s)", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir %s to be deleted", wt.Path)
	}
	updatedRun, _ := st.GetRun(ctx, runID)
	if updatedRun.WorktreePath != "" {
		t.Fatalf("expected WorktreePath cleared in SQLite, got %q", updatedRun.WorktreePath)
	}
}

func TestRetentionPruningDeletesOldestTerminalRunsAndArtifacts(t *testing.T) {
	srv, st, tmp := setupTestServer(t, nil)
	ctx := context.Background()

	// Lower retention limit in active config to 1 for test.
	srv.cfgMu.Lock()
	srv.cfg.Server.RetentionMaxRuns = 1
	srv.cfgMu.Unlock()

	base := time.Now().UTC().Add(-5 * time.Minute)
	oldID := "0194f1a2-0000-7000-8000-000000000010"
	newID := "0194f1a2-0000-7000-8000-000000000020"

	for idx, id := range []string{oldID, newID} {
		created := base.Add(time.Duration(idx) * time.Minute)
		fin := created.Add(5 * time.Second)
		if err := st.CreateRun(ctx, store.Run{
			ID: id, ProjectName: "orders-migration-test", Status: "VERIFIED", ConfigHash: "sha256:x",
			ConfigSnapshotYAML: "schema_version: \"1.0\"", LegacyPath: "./legacy", TargetPath: "./target",
			BestParityScore: 100, CurrentParityScore: 100, CurrentIteration: 1, MaxHealingAttempts: 3,
			CreatedAt: created, UpdatedAt: created, FinishedAt: &fin,
		}); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(tmp, "artifacts", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "test.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := srv.PruneRetention(ctx); err != nil {
		t.Fatalf("PruneRetention failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tmp, "artifacts", oldID)); !os.IsNotExist(err) {
		t.Errorf("expected old run artifact dir removed, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "artifacts", newID)); err != nil {
		t.Errorf("expected newest run artifact dir kept, stat err=%v", err)
	}
	if _, err := st.GetRun(ctx, newID); err != nil {
		t.Errorf("expected newest run kept in SQLite, err=%v", err)
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}
