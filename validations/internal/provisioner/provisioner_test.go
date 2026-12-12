package provisioner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

func TestRunCompileGatePassFailAndShellGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	// Empty command is a no-op pass.
	if err := RunCompileGate(ctx, dir, "", 5*time.Second, nil); err != nil {
		t.Fatalf("empty compile gate failed: %v", err)
	}

	// Shell metacharacters must be rejected immediately.
	err := RunCompileGate(ctx, dir, "go test ./... && rm -rf /", 5*time.Second, nil)
	var cgErr *CompileGateError
	if !errors.As(err, &cgErr) || !strings.Contains(cgErr.Output, "forbidden shell token") {
		t.Fatalf("expected CompileGateError for shell metacharacter, got: %v", err)
	}

	// Passing command using current Go binary.
	var buf bytes.Buffer
	em := ipc.NewEmitter(&buf, "validator", "run-1", 1)
	if err := RunCompileGate(ctx, dir, "go version", 10*time.Second, em); err != nil {
		t.Fatalf("go version compile gate failed: %v", err)
	}
	if !strings.Contains(buf.String(), `"stage":"compile_gate"`) {
		t.Errorf("expected compile_gate progress event, got: %s", buf.String())
	}

	// Failing command returns CompileGateError with non-zero exit code.
	err = RunCompileGate(ctx, dir, "go test ./nonexistent_pkg_xyz", 10*time.Second, nil)
	if !errors.As(err, &cgErr) || cgErr.ExitCode == 0 {
		t.Fatalf("expected failing CompileGateError, got: %v", err)
	}
}

func TestApplyTerraformMockBinaryMappingAndIsolation(t *testing.T) {
	binDir := t.TempDir()
	tfSrcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tfSrcDir, "main.tf"), []byte(`resource "aws_sqs_queue" "q" { name = "orders-created" }`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tfSrcDir, "localstack.tfvars"), []byte(`env = "test"`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create deterministic mock tflocal script in binDir to verify args, dummy AWS env,
	// state counting, and URL output rewriting without touching tfSrcDir.
	mockTFLocal := filepath.Join(binDir, "tflocal")
	script := `#!/usr/bin/env sh
set -eu
if [ "$AWS_ACCESS_KEY_ID" != "test" ] || [ "$AWS_SECRET_ACCESS_KEY" != "test" ]; then
  echo "missing dummy creds" >&2
  exit 2
fi
case "$1" in
  init|validate)
    exit 0
    ;;
  apply)
    printf '{"resources":[{"type":"aws_sqs_queue"},{"type":"aws_s3_bucket"}]}\n' > terraform.tfstate
    exit 0
    ;;
  output)
    printf '{"orders_queue_url":{"value":"%s/000000000000/orders-created"},"invoices_bucket_name":{"value":"orders-invoices"}}\n' "$AWS_ENDPOINT_URL"
    exit 0
    ;;
esac
`
	if err := os.WriteFile(mockTFLocal, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	var buf bytes.Buffer
	em := ipc.NewEmitter(&buf, "validator", "run-tf", 1)

	res, err := ApplyTerraform(
		context.Background(),
		config.TerraformConfig{
			Enabled:  true,
			Dir:      tfSrcDir,
			VarFiles: []string{"localstack.tfvars"},
			EnvOutputMapping: map[string]string{
				"orders_queue_url":     "SQS_ORDERS_QUEUE_URL",
				"invoices_bucket_name": "S3_INVOICES_BUCKET",
			},
		},
		"",
		"http://127.0.0.1:49155",
		"target-localstack",
		"us-east-1",
		em,
	)
	if err != nil {
		t.Fatalf("ApplyTerraform failed: %v", err)
	}
	if !res.Applied || res.ResourcesCount != 2 {
		t.Fatalf("unexpected terraform result: %+v", res)
	}
	if got := res.MappedEnvVars["SQS_ORDERS_QUEUE_URL"]; got != "http://target-localstack:4566/000000000000/orders-created" {
		t.Errorf("expected SQS URL rewritten to docker alias, got %q", got)
	}
	if got := res.MappedEnvVars["S3_INVOICES_BUCKET"]; got != "orders-invoices" {
		t.Errorf("unexpected S3 bucket env var: %q", got)
	}

	// Ensure source terraform directory was not polluted with state files.
	if _, err := os.Stat(filepath.Join(tfSrcDir, "terraform.tfstate")); !os.IsNotExist(err) {
		t.Error("source terraform directory was mutated with terraform.tfstate")
	}
}

func TestComputeTFDigestIgnoresOverridesAndState(t *testing.T) {
	t.Parallel()
	dirA := t.TempDir()
	dirB := t.TempDir()

	versionsTF := `terraform { required_providers { aws = { source = "hashicorp/aws", version = "~> 5.70" } } }`
	for _, d := range []string{dirA, dirB} {
		if err := os.WriteFile(filepath.Join(d, "versions.tf"), []byte(versionsTF), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirA, "_mc_localstack_override.tf"), []byte(`endpoints = "http://legacy:4566"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "_mc_localstack_override.tf"), []byte(`endpoints = "http://target:4566"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "terraform.tfstate"), []byte(`{"version":4}`), 0o644); err != nil {
		t.Fatal(err)
	}

	digestA, err := computeTFDigest(dirA)
	if err != nil {
		t.Fatalf("computeTFDigest(dirA) failed: %v", err)
	}
	digestB, err := computeTFDigest(dirB)
	if err != nil {
		t.Fatalf("computeTFDigest(dirB) failed: %v", err)
	}
	if digestA == "" || digestA != digestB {
		t.Fatalf("expected identical digests ignoring overrides/state, got A=%q B=%q", digestA, digestB)
	}

	if err := os.WriteFile(filepath.Join(dirB, "versions.tf"), []byte(versionsTF+" "), 0o644); err != nil {
		t.Fatal(err)
	}
	digestChanged, err := computeTFDigest(dirB)
	if err != nil {
		t.Fatalf("computeTFDigest(dirB changed) failed: %v", err)
	}
	if digestChanged == digestA {
		t.Fatalf("expected digest to change when versions.tf changes")
	}
}

func TestCopyDirPreserveModeExecutable(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), ".terraform")
	dst := filepath.Join(t.TempDir(), ".terraform")

	binRel := filepath.Join("providers", "registry.terraform.io", "hashicorp", "aws", "5.70.0", "linux_amd64", "terraform-provider-aws")
	binSrc := filepath.Join(src, binRel)
	if err := os.MkdirAll(filepath.Dir(binSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := copyDirPreserveMode(src, dst); err != nil {
		t.Fatalf("copyDirPreserveMode failed: %v", err)
	}

	info, err := os.Stat(filepath.Join(dst, binRel))
	if err != nil {
		t.Fatalf("stat copied provider binary: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit preserved on copied binary, got mode %v", info.Mode().Perm())
	}
}
