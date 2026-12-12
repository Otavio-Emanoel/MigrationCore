package healer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/shared/config"
)

// ExecuteRequest specifies one headless BYO-CLI invocation inside an isolated worktree.
type ExecuteRequest struct {
	WorktreeDir        string
	DiagnosticJSONPath string
	PromptFilePath     string
	PromptText         string
	Timeout            time.Duration
	OnOutput           func(stream, line string)
}

// ExecuteResult captures the exit code, timing, and timeout state of a CLI invocation.
type ExecuteResult struct {
	ExitCode   int
	TimedOut   bool
	DurationMS int64
	OutputTail []string
}

// AgentRunner abstracts headless local AI CLI providers.
type AgentRunner interface {
	Preflight(ctx context.Context) (string, error)
	Execute(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error)
}

// CLIAdapter invokes local AI CLIs (claude-code, antigravity, gemini-cli, codex, custom)
// directly without a shell, using strict env allowlisting and process-group killing.
type CLIAdapter struct {
	cfg      config.AIConfig
	redactor *security.Redactor
}

// NewCLIAdapter constructs an AgentRunner from config.AIConfig.
func NewCLIAdapter(cfg config.AIConfig, redactor *security.Redactor) *CLIAdapter {
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}
	return &CLIAdapter{
		cfg:      cfg,
		redactor: redactor,
	}
}

// Preflight verifies the configured CLI binary exists on $PATH and responds to --version.
func (a *CLIAdapter) Preflight(ctx context.Context) (string, error) {
	bin, _ := a.binaryAndCheckArgs()
	if bin == "" {
		return "", fmt.Errorf("ai.custom.command is empty")
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("CLI binary %q not found in PATH: %w", bin, err)
	}
	if a.cfg.Provider == "custom" {
		return path, nil
	}

	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, path, "--version")
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("CLI preflight %s --version failed: %w (%s)", bin, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// Execute runs the configured CLI headlessly inside req.WorktreeDir.
func (a *CLIAdapter) Execute(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	bin, args := a.buildInvocation(req)
	if bin == "" {
		return nil, fmt.Errorf("missing AI CLI binary for provider %q", a.cfg.Provider)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = time.Duration(a.cfg.TimeoutSeconds) * time.Second
	}
	if timeout <= 0 {
		timeout = 180 * time.Second
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = req.WorktreeDir
	cmd.Stdin = nil
	cmd.Env = a.allowedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start CLI %s: %w", bin, err)
	}

	var (
		wg       sync.WaitGroup
		tailMu   sync.Mutex
		tailLogs []string
	)
	consume := func(stream string, r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := a.redactor.RedactString(sc.Text())
			if req.OnOutput != nil {
				req.OnOutput(stream, line)
			}
			tailMu.Lock()
			tailLogs = append(tailLogs, line)
			if len(tailLogs) > 50 {
				tailLogs = tailLogs[len(tailLogs)-50:]
			}
			tailMu.Unlock()
		}
	}

	wg.Add(2)
	go consume("stdout", stdoutPipe)
	go consume("stderr", stderrPipe)

	wg.Wait()
	waitErr := cmd.Wait()
	durMS := time.Since(start).Milliseconds()

	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	return &ExecuteResult{
		ExitCode:   exitCode,
		TimedOut:   timedOut,
		DurationMS: durMS,
		OutputTail: tailLogs,
	}, waitErr
}

func (a *CLIAdapter) binaryAndCheckArgs() (string, []string) {
	switch a.cfg.Provider {
	case "claude-code":
		return "claude", []string{"--version"}
	case "antigravity":
		return "agy", []string{"--version"}
	case "gemini-cli":
		return "gemini", []string{"--version"}
	case "codex":
		return "codex", []string{"--version"}
	case "custom":
		return a.cfg.Custom.Command, nil
	default:
		return "", nil
	}
}

func (a *CLIAdapter) buildInvocation(req ExecuteRequest) (string, []string) {
	switch a.cfg.Provider {
	case "claude-code":
		args := []string{
			"-p", req.PromptText,
			"--output-format", "stream-json",
			"--verbose",
			"--permission-mode", "acceptEdits",
			"--allowedTools", "Read,Edit,Write,Bash(go test:*)",
		}
		if a.cfg.Model != "" && a.cfg.Model != "default" {
			args = append(args, "--model", a.cfg.Model)
		}
		return "claude", args

	case "antigravity":
		args := []string{
			"-p", req.PromptText,
			"--mode", "accept-edits",
			"--output-format", "stream-json",
			"--disable-slash-commands",
		}
		if a.cfg.Model != "" && a.cfg.Model != "default" {
			args = append(args, "--model", a.cfg.Model)
		}
		return "agy", args

	case "gemini-cli":
		args := []string{
			"-p", req.PromptText,
			"--output-format", "stream-json",
			"--approval-mode", "auto_edit",
		}
		if a.cfg.Model != "" && a.cfg.Model != "default" {
			args = append(args, "--model", a.cfg.Model)
		}
		return "gemini", args

	case "codex":
		args := []string{
			"exec", "--full-auto",
			"--cd", req.WorktreeDir,
		}
		if a.cfg.Model != "" && a.cfg.Model != "default" {
			args = append(args, "--model", a.cfg.Model)
		}
		args = append(args, req.PromptText)
		return "codex", args

	case "custom":
		args := make([]string, 0, len(a.cfg.Custom.Args))
		for _, arg := range a.cfg.Custom.Args {
			replaced := strings.ReplaceAll(arg, "{{work_dir}}", req.WorktreeDir)
			replaced = strings.ReplaceAll(replaced, "{{prompt_file}}", req.PromptFilePath)
			replaced = strings.ReplaceAll(replaced, "{{diagnostic_json}}", req.DiagnosticJSONPath)
			args = append(args, replaced)
		}
		return a.cfg.Custom.Command, args

	default:
		return "", nil
	}
}

func (a *CLIAdapter) allowedEnv() []string {
	allow := []string{
		"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR",
		"GOPATH", "GOMODCACHE", "GOCACHE",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
	}
	switch a.cfg.Provider {
	case "claude-code":
		allow = append(allow, "ANTHROPIC_API_KEY", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX")
	case "gemini-cli":
		allow = append(allow, "GEMINI_API_KEY", "GOOGLE_API_KEY")
	case "codex":
		allow = append(allow, "OPENAI_API_KEY")
	case "antigravity":
		allow = append(allow, "ANTIGRAVITY_API_KEY", "GEMINI_API_KEY")
	}

	env := make([]string, 0, len(allow)+1)
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "TERM=dumb", "GOWORK=off")
	return env
}
