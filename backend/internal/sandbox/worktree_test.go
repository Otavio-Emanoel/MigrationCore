package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/migrationcore/migrationcore/shared/config"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()

	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}

	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@migrationcore.local")

	if err := os.MkdirAll(filepath.Join(repo, "internal", "orders"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "internal", "orders", "handler.go"), []byte("package orders\n\nfunc Status() string { return \"PENDING\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "config.yaml"), []byte("schema_version: \"1.0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "initial commit")
	return repo
}

func defaultTestSecurityConfig() config.SecurityConfig {
	return config.SecurityConfig{
		AllowedPaths:     []string{"internal/**", "cmd/**"},
		ForbiddenPaths:   []string{"config.yaml", "validations/**", "workers/**", ".git/**", ".migrationcore/**"},
		MaxFilesModified: 5,
		MaxDiffLines:     50,
	}
}

func TestWorktreeLifecycleTamperGuardAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	targetRepo := initTempGitRepo(t)
	legacyRepo := t.TempDir()
	worktreesDir := filepath.Join(t.TempDir(), "worktrees")

	mgr := NewManager(targetRepo, legacyRepo, worktreesDir, defaultTestSecurityConfig())
	baseSHA, err := mgr.ResolveHeadSHA(ctx, targetRepo)
	if err != nil {
		t.Fatalf("ResolveHeadSHA failed: %v", err)
	}

	wt, err := mgr.CreateWorktree(ctx, "run-sandbox-1", baseSHA)
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	t.Cleanup(func() { _ = mgr.RemoveWorktree(context.Background(), wt) })

	// 1. No changes -> ErrNoChangesProduced
	if _, err := mgr.InspectAndGuard(ctx, wt); !errors.Is(err, ErrNoChangesProduced) {
		t.Fatalf("expected ErrNoChangesProduced, got %v", err)
	}

	// 2. Valid edit inside allowed_paths -> passes Tamper Guard and commits checkpoint
	handlerPath := filepath.Join(wt.Path, "internal", "orders", "handler.go")
	if err := os.WriteFile(handlerPath, []byte("package orders\n\nfunc Status() string { return \"CONFIRMED\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := mgr.InspectAndGuard(ctx, wt)
	if err != nil {
		t.Fatalf("InspectAndGuard valid edit failed: %v", err)
	}
	if len(report.FilesModified) != 1 || report.FilesModified[0] != "internal/orders/handler.go" || report.LinesAdded != 1 {
		t.Errorf("unexpected diff report: %+v", report)
	}

	bestSHA, err := mgr.CommitCheckpoint(ctx, wt, 1)
	if err != nil {
		t.Fatalf("CommitCheckpoint failed: %v", err)
	}
	if bestSHA == baseSHA {
		t.Fatal("expected new commit SHA after checkpoint")
	}

	// Ensure main repo working tree was NEVER modified.
	mainContent, err := os.ReadFile(filepath.Join(targetRepo, "internal", "orders", "handler.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainContent), "PENDING") {
		t.Fatalf("main target repo working tree was mutated: %s", string(mainContent))
	}

	// 3. Export patch & branch
	patch, err := mgr.ExportPatch(ctx, wt, baseSHA, bestSHA)
	if err != nil || !strings.Contains(patch, "+func Status() string { return \"CONFIRMED\" }") {
		t.Fatalf("ExportPatch unexpected: err=%v patch=%s", err, patch)
	}
	if err := mgr.CreateExportBranch(ctx, "migrationcore/run-sandbox-1", bestSHA); err != nil {
		t.Fatalf("CreateExportBranch failed: %v", err)
	}
	if err := mgr.CreateExportBranch(ctx, "main", bestSHA); err == nil {
		t.Fatal("expected refusal when trying to export onto 'main'")
	}

	// 4. Forbidden path tampering -> PolicyViolationError + RollbackTo restores bestSHA
	if err := os.WriteFile(filepath.Join(wt.Path, "config.yaml"), []byte("hacked: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = mgr.InspectAndGuard(ctx, wt)
	var pvErr *PolicyViolationError
	if !errors.As(err, &pvErr) || pvErr.Rule != "forbidden_path" {
		t.Fatalf("expected forbidden_path PolicyViolationError, got %v", err)
	}
	if err := mgr.RollbackTo(ctx, wt, bestSHA); err != nil {
		t.Fatalf("RollbackTo failed: %v", err)
	}

	// 5. Escaping symlink inside allowed_paths -> PolicyViolationError
	outsideFile := filepath.Join(t.TempDir(), "host_secret.txt")
	_ = os.WriteFile(outsideFile, []byte("secret"), 0o600)
	linkPath := filepath.Join(wt.Path, "internal", "orders", "leak.go")
	if err := os.Symlink(outsideFile, linkPath); err == nil {
		_, err = mgr.InspectAndGuard(ctx, wt)
		if !errors.As(err, &pvErr) || pvErr.Rule != "symlink_escape" {
			t.Fatalf("expected symlink_escape PolicyViolationError, got %v", err)
		}
		_ = mgr.RollbackTo(ctx, wt, bestSHA)
	}

	// 6. Diff line explosion -> PolicyViolationError
	var bigContent strings.Builder
	bigContent.WriteString("package orders\n")
	for i := 0; i < 80; i++ {
		bigContent.WriteString("// extra line\n")
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "internal", "orders", "big.go"), []byte(bigContent.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = mgr.InspectAndGuard(ctx, wt)
	if !errors.As(err, &pvErr) || pvErr.Rule != "max_diff_lines" {
		t.Fatalf("expected max_diff_lines PolicyViolationError, got %v", err)
	}
	if err := mgr.RollbackTo(ctx, wt, bestSHA); err != nil {
		t.Fatal(err)
	}

	// 7. RemoveWorktree cleans up directory cleanly
	if err := mgr.RemoveWorktree(ctx, wt); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Errorf("expected worktree dir removed, still exists: %s", wt.Path)
	}
}
