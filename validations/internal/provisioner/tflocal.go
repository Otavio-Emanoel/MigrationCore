package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

const dockerTerraformImage = "hashicorp/terraform:1.9"

// tfPluginInitMu serializes only containerized `terraform init` and bundle population.
var tfPluginInitMu sync.Mutex

// InfraError indicates a Docker, LocalStack, or Terraform/tflocal provisioning failure.
type InfraError struct {
	Stage   string
	Message string
	Cause   error
}

func (e *InfraError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("infra error at %s: %s: %v", e.Stage, e.Message, e.Cause)
	}
	return fmt.Sprintf("infra error at %s: %s", e.Stage, e.Message)
}

func (e *InfraError) Unwrap() error {
	return e.Cause
}

// TerraformResult summarizes outputs and environment variables produced by tflocal apply.
type TerraformResult struct {
	Applied        bool
	ResourcesCount int
	Outputs        map[string]string
	MappedEnvVars  map[string]string
}

type terraformMode int

const (
	tfModeTFLocal terraformMode = iota
	tfModeTerraform
	tfModeDocker
)

type terraformRunner struct {
	mode           terraformMode
	bin            string
	dockerNetwork  string
	bundleCacheDir string
	selinux        bool
}

// ApplyTerraform copies tfCfg.Dir into an isolated temporary workspace, provisions resources against
// LocalStack at localstackHostEndpoint using tflocal (or terraform with generated LocalStack overrides),
// and maps configured Terraform outputs into target container environment variables.
func ApplyTerraform(
	ctx context.Context,
	tfCfg config.TerraformConfig,
	baseDir string,
	localstackHostEndpoint string,
	localstackDockerAlias string,
	region string,
	emitter *ipc.Emitter,
) (*TerraformResult, error) {
	return ApplyTerraformWithNetwork(ctx, tfCfg, baseDir, localstackHostEndpoint, localstackDockerAlias, "", region, emitter)
}

// ApplyTerraformWithNetwork behaves like ApplyTerraform and attaches Dockerized Terraform runs
// to dockerNetworkName when host tflocal/terraform binaries are not installed.
func ApplyTerraformWithNetwork(
	ctx context.Context,
	tfCfg config.TerraformConfig,
	baseDir string,
	localstackHostEndpoint string,
	localstackDockerAlias string,
	dockerNetworkName string,
	region string,
	emitter *ipc.Emitter,
) (*TerraformResult, error) {
	if !tfCfg.Enabled {
		return &TerraformResult{
			Applied:       false,
			Outputs:       map[string]string{},
			MappedEnvVars: map[string]string{},
		}, nil
	}

	runner, err := resolveTerraformRunner(dockerNetworkName)
	if err != nil {
		return nil, &InfraError{
			Stage:   "tflocal_lookup",
			Message: "neither tflocal, terraform, nor docker binary found in PATH",
			Cause:   err,
		}
	}

	srcDir := tfCfg.Dir
	if !filepath.IsAbs(srcDir) && baseDir != "" {
		srcDir = filepath.Join(baseDir, srcDir)
	}
	info, err := os.Stat(srcDir)
	if err != nil || !info.IsDir() {
		return nil, &InfraError{
			Stage:   "tflocal_dir",
			Message: fmt.Sprintf("terraform directory %q does not exist", srcDir),
			Cause:   err,
		}
	}

	// Work on an isolated copy so .terraform/ and terraform.tfstate never pollute the target repo/worktree.
	workDir, err := os.MkdirTemp("", "mc-tflocal-*")
	if err != nil {
		return nil, &InfraError{Stage: "tflocal_tmpdir", Message: "create temp dir", Cause: err}
	}
	_ = os.Chmod(workDir, 0o777)
	defer func() { _ = os.RemoveAll(workDir) }()

	if err := copyDirContents(srcDir, workDir); err != nil {
		return nil, &InfraError{Stage: "tflocal_copy", Message: "copy terraform files", Cause: err}
	}

	effectiveTFEndpoint := localstackHostEndpoint
	if runner.mode == tfModeDocker && dockerNetworkName != "" && localstackDockerAlias != "" {
		effectiveTFEndpoint = "http://" + localstackDockerAlias + ":4566"
	}

	if runner.mode != tfModeTFLocal {
		override := generateLocalStackOverrideTF(effectiveTFEndpoint, region)
		if err := os.WriteFile(filepath.Join(workDir, "_mc_localstack_override.tf"), []byte(override), 0o644); err != nil {
			return nil, &InfraError{Stage: "tflocal_override", Message: "write localstack override", Cause: err}
		}
	}

	env := buildLocalStackTerraformEnv(effectiveTFEndpoint, region)

	if emitter != nil {
		_ = emitter.EmitProgress("tflocal_apply", "Initializing and applying Terraform manifests against LocalStack", 40)
	}

	if err := runner.initWithCacheLock(ctx, workDir, env); err != nil {
		return nil, &InfraError{Stage: "tflocal_init", Message: "terraform init failed", Cause: err}
	}
	if _, err := runner.exec(ctx, workDir, env, 45*time.Second, "validate", "-no-color"); err != nil {
		return nil, &InfraError{Stage: "tflocal_validate", Message: "terraform validate failed", Cause: err}
	}

	applyArgs := []string{"apply", "-auto-approve", "-input=false", "-no-color"}
	for _, vf := range tfCfg.VarFiles {
		applyArgs = append(applyArgs, "-var-file="+vf)
	}
	if _, err := runner.exec(ctx, workDir, env, 180*time.Second, applyArgs...); err != nil {
		return nil, &InfraError{Stage: "tflocal_apply", Message: "terraform apply failed", Cause: err}
	}

	outRaw, err := runner.exec(ctx, workDir, env, 30*time.Second, "output", "-json")
	if err != nil {
		return nil, &InfraError{Stage: "tflocal_output", Message: "terraform output failed", Cause: err}
	}

	outputs, err := parseTerraformOutputsJSON(outRaw)
	if err != nil {
		return nil, &InfraError{Stage: "tflocal_output", Message: "parse terraform outputs", Cause: err}
	}

	resCount := countStateResources(filepath.Join(workDir, "terraform.tfstate"))

	mappedEnv := make(map[string]string, len(tfCfg.EnvOutputMapping))
	for outKey, envVar := range tfCfg.EnvOutputMapping {
		if val, ok := outputs[outKey]; ok {
			// Rewrite host loopback endpoint in URL outputs (e.g., SQS queue URL) to Docker network alias for app containers.
			if localstackDockerAlias != "" && localstackHostEndpoint != "" {
				val = strings.ReplaceAll(val, localstackHostEndpoint, "http://"+localstackDockerAlias+":4566")
			}
			mappedEnv[envVar] = val
		}
	}

	if emitter != nil {
		_ = emitter.EmitProgress("tflocal_apply", fmt.Sprintf("Applied %d AWS resource(s) in LocalStack", resCount), 55)
	}

	return &TerraformResult{
		Applied:        true,
		ResourcesCount: resCount,
		Outputs:        outputs,
		MappedEnvVars:  mappedEnv,
	}, nil
}

func resolveTerraformRunner(dockerNetworkName string) (*terraformRunner, error) {
	if p, err := exec.LookPath("tflocal"); err == nil {
		return &terraformRunner{mode: tfModeTFLocal, bin: p}, nil
	}
	if p, err := exec.LookPath("terraform"); err == nil {
		return &terraformRunner{mode: tfModeTerraform, bin: p}, nil
	}
	if p, err := exec.LookPath("docker"); err == nil {
		bundleDir := filepath.Join(os.TempDir(), "mc-tf-bundles")
		_ = os.MkdirAll(bundleDir, 0o755)
		return &terraformRunner{
			mode:           tfModeDocker,
			bin:            p,
			dockerNetwork:  dockerNetworkName,
			bundleCacheDir: bundleDir,
			selinux:        isSELinuxEnforcing(),
		}, nil
	}
	return nil, fmt.Errorf("missing tflocal, terraform, and docker in PATH")
}

func (r *terraformRunner) initWithCacheLock(ctx context.Context, workDir string, env []string) error {
	if r.mode != tfModeDocker {
		_, err := r.exec(ctx, workDir, env, 180*time.Second, "init", "-input=false", "-no-color")
		return err
	}

	tfPluginInitMu.Lock()
	defer tfPluginInitMu.Unlock()

	digest, err := computeTFDigest(workDir)
	if err != nil {
		_, initErr := r.exec(ctx, workDir, env, 180*time.Second, "init", "-input=false", "-no-color")
		return initErr
	}

	bundleDir := filepath.Join(r.bundleCacheDir, digest)
	readyPath := filepath.Join(bundleDir, ".ready")
	if _, statErr := os.Stat(readyPath); statErr != nil {
		stagingDir, err := os.MkdirTemp(r.bundleCacheDir, ".staging-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(stagingDir) }()

		if err := copyDirContents(workDir, stagingDir); err != nil {
			return err
		}
		if _, err := r.exec(ctx, stagingDir, env, 180*time.Second, "init", "-input=false", "-no-color"); err != nil {
			return err
		}

		bundleStage, err := os.MkdirTemp(r.bundleCacheDir, ".bundle-*")
		if err != nil {
			return err
		}
		promoted := false
		defer func() {
			if !promoted {
				_ = os.RemoveAll(bundleStage)
			}
		}()

		stageTF := filepath.Join(stagingDir, ".terraform")
		bundleTF := filepath.Join(bundleStage, ".terraform")
		if err := os.Rename(stageTF, bundleTF); err != nil {
			if err := copyDirPreserveMode(stageTF, bundleTF); err != nil {
				return err
			}
		}

		stageLock := filepath.Join(stagingDir, ".terraform.lock.hcl")
		if lockInfo, err := os.Stat(stageLock); err == nil {
			bundleLock := filepath.Join(bundleStage, ".terraform.lock.hcl")
			if err := os.Rename(stageLock, bundleLock); err != nil {
				if err := copyFilePreserveMode(stageLock, bundleLock, lockInfo.Mode().Perm()); err != nil {
					return err
				}
			}
		}

		if err := os.WriteFile(filepath.Join(bundleStage, ".ready"), []byte("ok\n"), 0o644); err != nil {
			return err
		}

		if err := os.Rename(bundleStage, bundleDir); err != nil {
			if _, checkErr := os.Stat(readyPath); checkErr != nil {
				return err
			}
		} else {
			promoted = true
		}
	}

	if err := copyDirPreserveMode(filepath.Join(bundleDir, ".terraform"), filepath.Join(workDir, ".terraform")); err != nil {
		return err
	}
	bundleLock := filepath.Join(bundleDir, ".terraform.lock.hcl")
	if info, err := os.Stat(bundleLock); err == nil {
		if err := copyFilePreserveMode(bundleLock, filepath.Join(workDir, ".terraform.lock.hcl"), info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func (r *terraformRunner) exec(ctx context.Context, workDir string, env []string, timeout time.Duration, tfArgs ...string) ([]byte, error) {
	if r.mode != tfModeDocker {
		return runTFCommand(ctx, r.bin, workDir, env, timeout, tfArgs...)
	}

	wsMount := workDir + ":/workspace"
	if r.selinux {
		wsMount += ":Z"
	}

	netMode := "host"
	if strings.TrimSpace(r.dockerNetwork) != "" {
		netMode = r.dockerNetwork
	}

	dockerArgs := []string{
		"run", "--rm",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--label", "mc.managed=true",
		"--network", netMode,
		"-v", wsMount,
		"-w", "/workspace",
		"-e", "HOME=/tmp",
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "AWS_") || strings.HasPrefix(entry, "TF_") {
			dockerArgs = append(dockerArgs, "-e", entry)
		}
	}
	dockerArgs = append(dockerArgs, dockerTerraformImage)
	dockerArgs = append(dockerArgs, tfArgs...)

	return runTFCommand(ctx, r.bin, workDir, env, timeout, dockerArgs...)
}

func isSELinuxEnforcing() bool {
	raw, err := os.ReadFile("/sys/fs/selinux/enforce")
	return err == nil && strings.TrimSpace(string(raw)) == "1"
}

func buildLocalStackTerraformEnv(endpoint, region string) []string {
	if region == "" {
		region = "us-east-1"
	}
	env := []string{}
	for _, k := range []string{"PATH", "HOME", "USER", "TMPDIR", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	// Strictly dummy credentials isolated to LocalStack.
	env = append(env,
		"AWS_ACCESS_KEY_ID=test",
		"AWS_SECRET_ACCESS_KEY=test",
		"AWS_SESSION_TOKEN=test",
		"AWS_DEFAULT_REGION="+region,
		"AWS_REGION="+region,
		"AWS_ENDPOINT_URL="+endpoint,
		"TF_IN_AUTOMATION=1",
	)
	return env
}

func generateLocalStackOverrideTF(endpoint, region string) string {
	if region == "" {
		region = "us-east-1"
	}
	return fmt.Sprintf(`provider "aws" {
  region                      = %q
  access_key                  = "test"
  secret_key                  = "test"
  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_requesting_account_id  = true
  s3_use_path_style           = true

  endpoints {
    sqs      = %q
    s3       = %q
    dynamodb = %q
    sns      = %q
  }
}
`, region, endpoint, endpoint, endpoint, endpoint)
}

func runTFCommand(ctx context.Context, bin, dir string, env []string, timeout time.Duration, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", filepath.Base(bin), strings.Join(args, " "), err, tailText(string(out), 500))
	}
	return out, nil
}

func parseTerraformOutputsJSON(raw []byte) (map[string]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" {
		return map[string]string{}, nil
	}
	var parsed map[string]struct {
		Value any `json:"value"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(parsed))
	for k, v := range parsed {
		out[k] = fmt.Sprint(v.Value)
	}
	return out, nil
}

func countStateResources(statePath string) int {
	raw, err := os.ReadFile(statePath)
	if err != nil {
		return 0
	}
	var st struct {
		Resources []any `json:"resources"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return 0
	}
	return len(st.Resources)
}

func copyDirContents(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".terraform" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		target := filepath.Join(dst, rel)
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// computeTFDigest hashes all Terraform configuration and lock files in dir, excluding generated
// overrides and local state, so twins sharing identical provider declarations reuse one bundle.
func computeTFDigest(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".terraform" {
				return filepath.SkipDir
			}
			return nil
		}
		base := d.Name()
		if base == "_mc_localstack_override.tf" || strings.HasPrefix(base, "terraform.tfstate") {
			return nil
		}
		if strings.HasSuffix(base, ".tf") || strings.HasSuffix(base, ".tf.json") || base == ".terraform.lock.hcl" {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)

	h := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyDirPreserveMode(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}
		if d.IsDir() {
			mode := info.Mode().Perm()
			if mode == 0 {
				mode = 0o755
			}
			return os.MkdirAll(target, mode)
		}
		return copyFilePreserveMode(path, target, info.Mode().Perm())
	})
}

func copyFilePreserveMode(src, dst string, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}
