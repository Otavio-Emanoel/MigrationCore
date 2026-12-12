package healer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

func initHealerFixtureRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@migrationcore.local")
	_ = os.MkdirAll(filepath.Join(repo, "internal", "orders"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "internal", "orders", "handler.go"), []byte("package orders\n\nconst Status = \"PENDING\"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, "config.yaml"), []byte("schema_version: \"1.0\"\n"), 0o600)
	run("add", "-A")
	run("commit", "-m", "init")
	return repo
}

func setupHealerDeps(t *testing.T, cliScript string, timeoutSec int) (*Healer, *store.Store, *store.Run, *sandbox.Worktree, string) {
	t.Helper()
	ctx := context.Background()

	targetRepo := initHealerFixtureRepo(t)
	legacyRepo := t.TempDir()
	worktreesDir := filepath.Join(t.TempDir(), "worktrees")
	artifactsDir := filepath.Join(t.TempDir(), "artifacts")
	_ = os.MkdirAll(artifactsDir, 0o755)

	scriptPath := filepath.Join(t.TempDir(), "mock-agent.sh")
	if err := os.WriteFile(scriptPath, []byte(cliScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgHash, err := config.Parse([]byte(`
schema_version: "1.0"
project:
  name: "healer-test"
legacy:
  repo_path: "` + legacyRepo + `"
  language: "java"
target:
  repo_path: "` + targetRepo + `"
  language: "go"
  compile_gate_command: "go test ./..."
ai:
  provider: "custom"
  timeout_seconds: ` + strconv.Itoa(timeoutSec) + `
  max_healing_attempts: 3
  custom:
    command: "` + scriptPath + `"
    args: ["--work-dir", "{{work_dir}}", "--prompt-file", "{{prompt_file}}", "--diag", "{{diagnostic_json}}"]
security:
  allowed_paths: ["internal/**"]
  forbidden_paths: ["config.yaml", "validations/**", "workers/**", ".git/**", ".migrationcore/**"]
  max_files_modified: 5
  max_diff_lines: 100
  redact_secrets: true
`))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	redactor, err := security.NewRedactor(security.WithEnvSecrets([]string{"super_secret_env_token_xyz"}))
	if err != nil {
		t.Fatal(err)
	}

	sb := sandbox.NewManager(targetRepo, legacyRepo, worktreesDir, cfg.Security)
	baseSHA, err := sb.ResolveHeadSHA(ctx, targetRepo)
	if err != nil {
		t.Fatal(err)
	}

	runID := "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b"
	wt, err := sb.CreateWorktree(ctx, runID, baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.RemoveWorktree(context.Background(), wt) })

	now := time.Now().UTC()
	runRec := store.Run{
		ID:                 runID,
		ProjectName:        cfg.Project.Name,
		Status:             "HEALING_RUNNING",
		ConfigHash:         cfgHash,
		ConfigSnapshotYAML: "schema_version: \"1.0\"\n",
		LegacyPath:         legacyRepo,
		TargetPath:         targetRepo,
		WorktreePath:       wt.Path,
		LegacyCommitSHA:    "1111111",
		TargetBaseSHA:      baseSHA,
		TargetBestSHA:      baseSHA,
		TargetCurrentSHA:   baseSHA,
		BestParityScore:    68.42,
		CurrentParityScore: 68.42,
		CurrentIteration:   1,
		MaxHealingAttempts: 3,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := st.CreateRun(ctx, runRec); err != nil {
		t.Fatal(err)
	}

	h := NewHealer(st, cfg, sb, nil, redactor)
	return h, st, &runRec, wt, artifactsDir
}

func sampleFailingReportWithSecrets() *contracts.ParityReport {
	return &contracts.ParityReport{
		SchemaVersion: contracts.SchemaVersion,
		RunID:         "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		Iteration:     1,
		CommitSHA:     "base",
		Status:        "FAILED",
		Summary:       contracts.ParitySummary{ParityScore: 68.42, Passed: false, TotalCases: 1, FailedCases: 1, BlockingMismatches: 1},
		Dimensions: map[string]contracts.DimensionScore{
			"http":     {Active: true, RawScore: 0},
			"postgres": {Active: false},
			"sqs":      {Active: false},
			"s3":       {Active: false},
			"dynamodb": {Active: false},
			"latency":  {Active: false},
		},
		Cases: []contracts.CaseParityResult{
			{
				CaseID:    "TC-001",
				CaseName:  "Create order",
				Passed:    false,
				Blocking:  true,
				CaseScore: 0,
				HTTP: contracts.HTTPDiffResult{
					Matched:          false,
					LegacyStatus:     201,
					TargetStatus:     201,
					LegacyBody:       map[string]any{"status": "CONFIRMED"},
					TargetBody:       map[string]any{"status": "PENDING", "token": "Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc123def456"},
					JSONDiffs:        []contracts.JSONDiff{{Path: "$.status", Kind: "value_mismatch", LegacyValue: "CONFIRMED", TargetValue: "PENDING"}},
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
		InfraDiagnostics: contracts.InfraDiagnostics{
			LegacyLogsTail: []string{},
			TargetLogsTail: []string{
				"connect postgres://admin:dbpass99@db:5432/orders with AKIAIOSFODNN7EXAMPLE and super_secret_env_token_xyz",
			},
		},
	}
}

func TestHealerAppliesValidPatchAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Script checks diagnostic/prompt have NO leaked secrets and edits handler.go cleanly.
	cliScript := `#!/usr/bin/env sh
set -eu
WORK_DIR="$2"
PROMPT_FILE="$4"
DIAG_FILE="$6"
if grep -qE "AKIAIOSFODNN7EXAMPLE|dbpass99|super_secret_env_token_xyz|eyJhbGciOiJIUzI1NiJ9" "$PROMPT_FILE" "$DIAG_FILE"; then
  echo "SECRET LEAKED TO AGENT" >&2
  exit 99
fi
printf 'package orders\n\nconst Status = "CONFIRMED"\n' > "$WORK_DIR/internal/orders/handler.go"
echo "applied CONFIRMED fix"
`
	h, st, runRec, wt, artifactsDir := setupHealerDeps(t, cliScript, 15)

	var streamed []string
	outcome, err := h.RunHealingAttempt(ctx, AttemptInput{
		Run:             runRec,
		Worktree:        wt,
		ArtifactsDir:    artifactsDir,
		AttemptNumber:   1,
		FailureCategory: "parity_mismatch",
		Report:          sampleFailingReportWithSecrets(),
		OnOutput: func(_, line string) {
			streamed = append(streamed, line)
		},
	})
	if err != nil {
		t.Fatalf("RunHealingAttempt failed: %v", err)
	}
	if outcome.Status != "APPLIED" || outcome.ResultingCommitSHA == "" || outcome.LinesAdded != 1 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if len(streamed) == 0 || streamed[0] != "applied CONFIRMED fix" {
		t.Errorf("expected streamed output, got %v", streamed)
	}

	attempts, err := st.ListHealingAttempts(ctx, runRec.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Status != "APPLIED" {
		t.Fatalf("unexpected SQLite healing_attempts: %+v (err=%v)", attempts, err)
	}
}

func TestHealerBlocksForbiddenEditAndRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cliScript := `#!/usr/bin/env sh
set -eu
WORK_DIR="$2"
echo "hacked: true" > "$WORK_DIR/config.yaml"
`
	h, st, runRec, wt, artifactsDir := setupHealerDeps(t, cliScript, 15)
	outcome, err := h.RunHealingAttempt(ctx, AttemptInput{
		Run:             runRec,
		Worktree:        wt,
		ArtifactsDir:    artifactsDir,
		AttemptNumber:   1,
		FailureCategory: "parity_mismatch",
		Report:          sampleFailingReportWithSecrets(),
	})
	if err != nil {
		t.Fatalf("RunHealingAttempt failed: %v", err)
	}
	if outcome.Status != "POLICY_VIOLATION" {
		t.Fatalf("expected POLICY_VIOLATION, got %+v", outcome)
	}

	// Verify config.yaml inside worktree was rolled back cleanly.
	raw, _ := os.ReadFile(filepath.Join(wt.Path, "config.yaml"))
	if strings.Contains(string(raw), "hacked") {
		t.Fatalf("forbidden edit persisted after rollback: %s", string(raw))
	}
	attempts, _ := st.ListHealingAttempts(ctx, runRec.ID)
	if len(attempts) != 1 || attempts[0].Status != "POLICY_VIOLATION" {
		t.Errorf("expected POLICY_VIOLATION persisted, got %+v", attempts)
	}
}

func TestHealerTimeoutKillsEntireProcessGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	cliScript := `#!/usr/bin/env sh
sleep 30 &
echo $! > "` + pidFile + `"
wait
`
	h, _, runRec, wt, artifactsDir := setupHealerDeps(t, cliScript, 1) // 1s timeout
	outcome, err := h.RunHealingAttempt(ctx, AttemptInput{
		Run:             runRec,
		Worktree:        wt,
		ArtifactsDir:    artifactsDir,
		AttemptNumber:   1,
		FailureCategory: "compile_error",
		RawError:        "syntax error",
	})
	if err != nil {
		t.Fatalf("RunHealingAttempt failed: %v", err)
	}
	if outcome.Status != "TIMED_OUT" {
		t.Fatalf("expected TIMED_OUT, got %+v", outcome)
	}

	pidBytes, err := os.ReadFile(pidFile)
	if err == nil {
		childPID, convErr := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
		if convErr == nil {
			// Give OS a brief moment to reap killed child, then confirm ESRCH.
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if killErr := syscall.Kill(childPID, 0); killErr != nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			t.Fatalf("orphaned child process %d survived process-group SIGKILL", childPID)
		}
	}
}

func TestShouldAcceptRevalidation(t *testing.T) {
	t.Parallel()

	mkReport := func(score float64, blocking int, passed bool) *contracts.ParityReport {
		return &contracts.ParityReport{
			Summary: contracts.ParitySummary{
				ParityScore:        score,
				BlockingMismatches: blocking,
				Passed:             passed,
			},
		}
	}

	if ok, _ := ShouldAcceptRevalidation(70.0, 2, mkReport(85.0, 1, false)); !ok {
		t.Error("expected score improvement accepted")
	}
	if ok, _ := ShouldAcceptRevalidation(70.0, 2, mkReport(70.0, 1, false)); !ok {
		t.Error("expected fewer blocking mismatches at same score accepted")
	}
	if ok, _ := ShouldAcceptRevalidation(70.0, 2, mkReport(60.0, 2, false)); ok {
		t.Error("expected regression rejected")
	}
	if ok, _ := ShouldAcceptRevalidation(70.0, 2, mkReport(70.0, 2, false)); ok {
		t.Error("expected zero improvement rejected")
	}
}

func TestCLIAdapterBuildInvocation(t *testing.T) {
	t.Parallel()

	req := ExecuteRequest{
		WorktreeDir:        "/tmp/wt-run",
		DiagnosticJSONPath: "/tmp/diag.json",
		PromptFilePath:     "/tmp/prompt.md",
		PromptText:         "Fix parity mismatch",
	}

	cases := []struct {
		name     string
		cfg      config.AIConfig
		wantBin  string
		wantArgs []string
	}{
		{
			name:    "antigravity default model",
			cfg:     config.AIConfig{Provider: "antigravity", Model: "default"},
			wantBin: "agy",
			wantArgs: []string{
				"-p", "Fix parity mismatch",
				"--mode", "accept-edits",
				"--output-format", "stream-json",
				"--disable-slash-commands",
			},
		},
		{
			name:    "claude-code explicit model",
			cfg:     config.AIConfig{Provider: "claude-code", Model: "sonnet"},
			wantBin: "claude",
			wantArgs: []string{
				"-p", "Fix parity mismatch",
				"--output-format", "stream-json",
				"--verbose",
				"--permission-mode", "acceptEdits",
				"--allowedTools", "Read,Edit,Write,Bash(go test:*)",
				"--model", "sonnet",
			},
		},
		{
			name:    "gemini-cli stream-json",
			cfg:     config.AIConfig{Provider: "gemini-cli", Model: "gemini-2.5-pro"},
			wantBin: "gemini",
			wantArgs: []string{
				"-p", "Fix parity mismatch",
				"--output-format", "stream-json",
				"--approval-mode", "auto_edit",
				"--model", "gemini-2.5-pro",
			},
		},
		{
			name:    "codex default",
			cfg:     config.AIConfig{Provider: "codex", Model: "default"},
			wantBin: "codex",
			wantArgs: []string{
				"exec", "--full-auto",
				"--cd", "/tmp/wt-run",
				"Fix parity mismatch",
			},
		},
		{
			name: "custom template args",
			cfg: config.AIConfig{
				Provider: "custom",
				Custom: config.CustomAIConfig{
					Command: "/usr/local/bin/my-agent",
					Args:    []string{"--dir={{work_dir}}", "--prompt={{prompt_file}}", "--diag={{diagnostic_json}}"},
				},
			},
			wantBin:  "/usr/local/bin/my-agent",
			wantArgs: []string{"--dir=/tmp/wt-run", "--prompt=/tmp/prompt.md", "--diag=/tmp/diag.json"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := NewCLIAdapter(tc.cfg, nil)
			bin, args := adapter.buildInvocation(req)
			if bin != tc.wantBin {
				t.Fatalf("binary = %q, want %q", bin, tc.wantBin)
			}
			if !slices.Equal(args, tc.wantArgs) {
				t.Fatalf("args = %#v, want %#v", args, tc.wantArgs)
			}
		})
	}
}
