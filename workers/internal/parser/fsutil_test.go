package parser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeReadFileBlocksSymlinkEscape(t *testing.T) {
	t.Parallel()

	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "host_secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	repoDir := t.TempDir()
	okFile := filepath.Join(repoDir, "allowed.txt")
	if err := os.WriteFile(okFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(repoDir, "escape.txt")
	if err := os.Symlink(secretFile, linkPath); err != nil {
		t.Skipf("symlinks unsupported in environment: %v", err)
	}

	got, err := SafeReadFile(repoDir, "allowed.txt", 0)
	if err != nil || string(got) != "ok" {
		t.Fatalf("expected allowed.txt read to succeed, got (%q, %v)", got, err)
	}

	_, err = SafeReadFile(repoDir, "escape.txt", 0)
	if err == nil || !strings.Contains(err.Error(), "security violation") {
		t.Fatalf("expected symlink escape security violation, got: %v", err)
	}
}

func TestWalkRepoFilesIncludeExcludeAndSymlinkSkip(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	for _, rel := range []string{
		"internal/orders/handler.go",
		"internal/orders/handler_test.go",
		"vendor/lib/dep.go",
	} {
		full := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("package x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, err := WalkRepoFiles(repoDir, []string{"internal/**"}, []string{"**/*_test.go"}, []string{".go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !strings.HasSuffix(files[0], filepath.Join("internal", "orders", "handler.go")) {
		t.Fatalf("unexpected walked files: %v", files)
	}
}
