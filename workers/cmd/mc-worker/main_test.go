package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

func TestMCWorkerCLIDiscoverEndToEnd(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.yaml")
	outPath := filepath.Join(tmp, "artifacts", "test-plan.json")
	testdataDir, err := filepath.Abs(filepath.Join("..", "..", "testdata"))
	if err != nil {
		t.Fatal(err)
	}

	cfgContent := `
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
ai:
  provider: "claude-code"
`
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"discover",
		"--config", cfgPath,
		"--base-dir", testdataDir,
		"--run-id", "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		"--out", outPath,
	}, &stdout, &stderr)

	if code != ipc.ExitOK {
		t.Fatalf("mc-worker exit = %d; want 0 (stderr=%s)", code, stderr.String())
	}

	// Every stdout line must decode as a valid NDJSONEvent.
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) < 5 {
		t.Fatalf("expected progress + artifact NDJSON lines, got %d: %s", len(lines), stdout.String())
	}
	var sawArtifact bool
	for _, line := range lines {
		ev, err := ipc.DecodeLine([]byte(line))
		if err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		if ev.Event == "artifact.written" && ev.Data["path"] == outPath {
			sawArtifact = true
		}
	}
	if !sawArtifact {
		t.Error("expected artifact.written event in stdout NDJSON")
	}

	plan, err := contracts.ReadJSON[contracts.TestPlan](outPath)
	if err != nil {
		t.Fatalf("ReadJSON test-plan failed: %v", err)
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("generated test-plan failed validation: %v", err)
	}
}

func TestMCWorkerCLIErrorExitCodes(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	if code := run([]string{"discover", "--config", "/missing/config.yaml", "--run-id", "r1", "--out", "/tmp/x.json"}, &stdout, &stderr); code != ipc.ExitConfigError {
		t.Errorf("missing config exit = %d; want %d", code, ipc.ExitConfigError)
	}

	// Empty repo -> ExitDiscoveryError (11)
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, "legacy"), 0o755)
	_ = os.MkdirAll(filepath.Join(tmp, "target"), 0o755)
	cfgPath := filepath.Join(tmp, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte(`
schema_version: "1.0"
project:
  name: "empty-test"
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
`), 0o600)

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"discover", "--config", cfgPath, "--run-id", "r2", "--out", filepath.Join(tmp, "out.json")}, &stdout, &stderr); code != ipc.ExitDiscoveryError {
		t.Errorf("zero contracts exit = %d; want %d (stderr=%s)", code, ipc.ExitDiscoveryError, stderr.String())
	}
}
