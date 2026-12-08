package api

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/healer"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/shared/config"
)

// PreflightCheck captures the result of one non-destructive environment prerequisite check.
type PreflightCheck struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Version  string `json:"version,omitempty"`
	Provider string `json:"provider,omitempty"`
	Detail   string `json:"detail"`
}

// PreflightReport summarizes environment readiness returned by GET /api/v1/preflight.
type PreflightReport struct {
	Ready     bool             `json:"ready"`
	CheckedAt time.Time        `json:"checked_at"`
	Checks    []PreflightCheck `json:"checks"`
}

// RunPreflight executes non-destructive checks for Docker, Terraform/tflocal, Git repos,
// mc-worker, mc-validator, and the configured BYO-CLI agent.
func RunPreflight(
	ctx context.Context,
	cfg *config.Config,
	baseDir string,
	workerBin string,
	validatorBin string,
	aiRunner healer.AgentRunner,
	redactor *security.Redactor,
) PreflightReport {
	checks := make([]PreflightCheck, 0, 6)
	checks = append(checks,
		checkDockerDaemon(ctx, redactor),
		checkTFLocal(ctx, cfg, redactor),
		checkGitRepos(ctx, cfg, baseDir, redactor),
		checkBinary("worker_binary", workerBin),
		checkBinary("validator_binary", validatorBin),
		checkAICLI(ctx, cfg, aiRunner, redactor),
	)

	ready := true
	for _, c := range checks {
		if !c.OK {
			ready = false
			break
		}
	}

	return PreflightReport{
		Ready:     ready,
		CheckedAt: time.Now().UTC(),
		Checks:    checks,
	}
}

func checkDockerDaemon(ctx context.Context, redactor *security.Redactor) PreflightCheck {
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		return PreflightCheck{
			Name:   "docker_daemon",
			OK:     false,
			Detail: "docker CLI binary not found in PATH",
		}
	}

	out, err := runCmdShort(ctx, "", dockerPath, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return PreflightCheck{
			Name:   "docker_daemon",
			OK:     false,
			Detail: redactMsg(redactor, "Docker daemon unreachable: "+msg),
		}
	}

	return PreflightCheck{
		Name:    "docker_daemon",
		OK:      true,
		Version: strings.TrimSpace(out),
		Detail:  "Docker daemon reachable",
	}
}

func checkTFLocal(ctx context.Context, cfg *config.Config, redactor *security.Redactor) PreflightCheck {
	if cfg != nil && !cfg.Target.Terraform.Enabled {
		return PreflightCheck{
			Name:   "tflocal",
			OK:     true,
			Detail: "Terraform provisioning disabled in config.yaml",
		}
	}

	if _, err := exec.LookPath("tflocal"); err != nil {
		if _, dockerErr := exec.LookPath("docker"); dockerErr == nil {
			return PreflightCheck{
				Name:    "tflocal",
				OK:      true,
				Version: "docker-fallback",
				Detail:  "Using containerized hashicorp/terraform:1.9 fallback via Docker (install tflocal/terraform for native execution)",
			}
		}
		return PreflightCheck{
			Name:   "tflocal",
			OK:     false,
			Detail: "tflocal binary not found in PATH (required when target.terraform.enabled is true)",
		}
	}
	tfPath, err := exec.LookPath("terraform")
	if err != nil {
		if _, dockerErr := exec.LookPath("docker"); dockerErr == nil {
			return PreflightCheck{
				Name:    "tflocal",
				OK:      true,
				Version: "docker-fallback",
				Detail:  "Using containerized hashicorp/terraform:1.9 fallback via Docker (terraform binary missing in PATH)",
			}
		}
		return PreflightCheck{
			Name:   "tflocal",
			OK:     false,
			Detail: "terraform binary not found in PATH alongside tflocal",
		}
	}

	verOut, verErr := runCmdShort(ctx, "", tfPath, "version")
	version := parseFirstLine(verOut)
	if verErr != nil {
		version = ""
	}
	if strings.HasPrefix(version, "Terraform v") {
		version = strings.TrimPrefix(version, "Terraform v")
	}

	return PreflightCheck{
		Name:    "tflocal",
		OK:      true,
		Version: version,
		Detail:  redactMsg(redactor, "tflocal and terraform binaries found"),
	}
}

func checkGitRepos(ctx context.Context, cfg *config.Config, baseDir string, redactor *security.Redactor) PreflightCheck {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return PreflightCheck{
			Name:   "git_repos",
			OK:     false,
			Detail: "git binary not found in PATH",
		}
	}

	verOut, _ := runCmdShort(ctx, "", gitPath, "--version")
	gitVer := strings.TrimSpace(strings.TrimPrefix(parseFirstLine(verOut), "git version "))

	if cfg == nil {
		return PreflightCheck{
			Name:    "git_repos",
			OK:      false,
			Version: gitVer,
			Detail:  "configuration is not loaded",
		}
	}

	legacyDir := resolvePath(baseDir, cfg.Legacy.RepoPath)
	info, err := os.Stat(legacyDir)
	if err != nil || !info.IsDir() {
		return PreflightCheck{
			Name:    "git_repos",
			OK:      false,
			Version: gitVer,
			Detail:  fmt.Sprintf("legacy.repo_path %q is not an accessible directory", cfg.Legacy.RepoPath),
		}
	}

	targetDir := resolvePath(baseDir, cfg.Target.RepoPath)
	tInfo, err := os.Stat(targetDir)
	if err != nil || !tInfo.IsDir() {
		return PreflightCheck{
			Name:    "git_repos",
			OK:      false,
			Version: gitVer,
			Detail:  fmt.Sprintf("target.repo_path %q is not an accessible directory", cfg.Target.RepoPath),
		}
	}

	insideOut, err := runCmdShort(ctx, targetDir, gitPath, "-C", targetDir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(insideOut) != "true" {
		return PreflightCheck{
			Name:    "git_repos",
			OK:      false,
			Version: gitVer,
			Detail:  redactMsg(redactor, fmt.Sprintf("target.repo_path %q must be a git repository for isolated worktree sandboxing", cfg.Target.RepoPath)),
		}
	}

	if _, err := runCmdShort(ctx, targetDir, gitPath, "-C", targetDir, "rev-parse", "HEAD"); err != nil {
		return PreflightCheck{
			Name:    "git_repos",
			OK:      false,
			Version: gitVer,
			Detail:  fmt.Sprintf("target.repo_path %q has no HEAD commit yet", cfg.Target.RepoPath),
		}
	}

	return PreflightCheck{
		Name:    "git_repos",
		OK:      true,
		Version: gitVer,
		Detail:  "legacy readable, target git repository ready",
	}
}

func checkBinary(name, bin string) PreflightCheck {
	trimmed := strings.TrimSpace(bin)
	if trimmed == "" {
		return PreflightCheck{
			Name:   name,
			OK:     false,
			Detail: "binary path not configured",
		}
	}
	if strings.ContainsRune(trimmed, os.PathSeparator) {
		info, err := os.Stat(trimmed)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return PreflightCheck{
				Name:   name,
				OK:     false,
				Detail: fmt.Sprintf("binary %q not executable", trimmed),
			}
		}
		return PreflightCheck{
			Name:   name,
			OK:     true,
			Detail: fmt.Sprintf("binary ready at %s", filepath.Base(trimmed)),
		}
	}
	found, err := exec.LookPath(trimmed)
	if err != nil {
		return PreflightCheck{
			Name:   name,
			OK:     false,
			Detail: fmt.Sprintf("binary %q not found in PATH", trimmed),
		}
	}
	return PreflightCheck{
		Name:   name,
		OK:     true,
		Detail: fmt.Sprintf("binary ready (%s)", found),
	}
}

func checkAICLI(
	ctx context.Context,
	cfg *config.Config,
	runner healer.AgentRunner,
	redactor *security.Redactor,
) PreflightCheck {
	provider := ""
	if cfg != nil {
		provider = cfg.AI.Provider
		if cfg.EffectiveMaxHealingAttempts() == 0 {
			return PreflightCheck{
				Name:     "ai_cli",
				OK:       true,
				Provider: provider,
				Detail:   "Self-healing disabled (ai.max_healing_attempts = 0)",
			}
		}
	}
	if runner == nil && cfg != nil {
		runner = healer.NewCLIAdapter(cfg.AI, redactor)
	}
	if runner == nil {
		return PreflightCheck{
			Name:     "ai_cli",
			OK:       false,
			Provider: provider,
			Detail:   "AI CLI runner not configured",
		}
	}

	ver, err := runner.Preflight(ctx)
	if err != nil {
		return PreflightCheck{
			Name:     "ai_cli",
			OK:       false,
			Provider: provider,
			Detail:   redactMsg(redactor, err.Error()),
		}
	}
	return PreflightCheck{
		Name:     "ai_cli",
		OK:       true,
		Provider: provider,
		Version:  parseFirstLine(ver),
		Detail:   fmt.Sprintf("%s CLI ready", provider),
	}
}

func runCmdShort(ctx context.Context, dir, bin string, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func parseFirstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

func redactMsg(redactor *security.Redactor, s string) string {
	if redactor == nil {
		return s
	}
	return redactor.RedactString(s)
}

func resolvePath(baseDir, p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) || baseDir == "" {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(baseDir, p))
}
