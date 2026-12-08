package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

func TestMCValidatorCLIConfigAndCompileGateExitCodes(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	if code := run([]string{"run", "--config", "/nonexistent/config.yaml", "--plan", "/tmp/p.json", "--run-id", "r1", "--out", "/tmp/out.json"}, &stdout, &stderr); code != ipc.ExitConfigError {
		t.Errorf("missing config exit = %d; want %d", code, ipc.ExitConfigError)
	}

	// Valid config + valid plan + failing compile_gate_command -> ExitCompileGateError (13)
	tmp := t.TempDir()
	targetDir := filepath.Join(tmp, "target")
	legacyDir := filepath.Join(tmp, "legacy")
	_ = os.MkdirAll(targetDir, 0o755)
	_ = os.MkdirAll(legacyDir, 0o755)

	cfgPath := filepath.Join(tmp, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte(`
schema_version: "1.0"
project:
  name: "validator-cli-test"
legacy:
  repo_path: "./legacy"
  language: "java"
target:
  repo_path: "./target"
  language: "go"
  compile_gate_command: "go test ./does_not_exist_xyz"
ai:
  provider: "claude-code"
`), 0o600)

	planPath := filepath.Join(tmp, "test-plan.json")
	_, err := contracts.WriteAtomicJSON(planPath, contracts.TestPlan{
		SchemaVersion: contracts.SchemaVersion,
		RunID:         "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		GeneratedAt:   time.Now().UTC(),
		SourceContracts: contracts.SourceContracts{
			HTTPRoutes:     []contracts.HTTPRoute{{Method: "GET", Path: "/healthz", SourceOrigin: "openapi"}},
			PostgresTables: []string{},
			AWSResources: contracts.AWSResources{
				SQSQueues:      []string{},
				S3Buckets:      []string{},
				DynamoDBTables: []string{},
			},
			EnvVars: []string{},
		},
		Seed: contracts.SeedConfig{SQLFiles: []string{}},
		Cases: []contracts.TestCase{
			{
				ID:     "TC-001",
				Name:   "healthz",
				Weight: 1.0,
				Request: contracts.HTTPRequestSpec{
					Method:  "GET",
					Path:    "/healthz",
					Headers: map[string]string{},
					Query:   map[string]string{},
				},
				SideEffectProbes: contracts.SideEffectProbes{
					PostgresTables: []string{},
					SQSQueues:      []string{},
					S3Buckets:      []string{},
					DynamoDBTables: []string{},
				},
			},
		},
		LoadScenarios: []contracts.LoadScenario{},
	})
	if err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	code := run([]string{
		"run",
		"--config", cfgPath,
		"--plan", planPath,
		"--target-dir", targetDir,
		"--base-dir", tmp,
		"--run-id", "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
		"--iteration", "1",
		"--out", filepath.Join(tmp, "parity-report.json"),
	}, &stdout, &stderr)
	if code != ipc.ExitCompileGateError {
		t.Errorf("compile gate failure exit = %d; want %d (stderr=%s)", code, ipc.ExitCompileGateError, stderr.String())
	}
}
