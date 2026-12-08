package orchestrator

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
	"github.com/migrationcore/migrationcore/shared/ipc"
)

// WorkerDiscoverReq configures a single mc-worker discover subprocess call.
type WorkerDiscoverReq struct {
	ConfigPath string
	BaseDir    string
	RunID      string
	OutPath    string
	Timeout    time.Duration
	OnEvent    func(ev ipc.NDJSONEvent)
}

// ValidatorRunReq configures a single mc-validator run subprocess call.
type ValidatorRunReq struct {
	ConfigPath string
	BaseDir    string
	PlanPath   string
	TargetDir  string
	RunID      string
	Iteration  int
	CommitSHA  string
	OutPath    string
	Timeout    time.Duration
	OnEvent    func(ev ipc.NDJSONEvent)
}

// SubprocessResult captures exit status, redacted stderr, and timeout flag from mc-worker/mc-validator.
type SubprocessResult struct {
	ExitCode   int
	TimedOut   bool
	StderrTail string
	DurationMS int64
}

// SubprocessExecutor abstracts execution of mc-worker and mc-validator binaries.
type SubprocessExecutor interface {
	RunWorkerDiscover(ctx context.Context, req WorkerDiscoverReq) (*SubprocessResult, error)
	RunValidator(ctx context.Context, req ValidatorRunReq) (*SubprocessResult, error)
}

// CLIExecutor runs mc-worker and mc-validator directly without a shell using process-group isolation.
type CLIExecutor struct {
	WorkerBinary    string
	ValidatorBinary string
	Redactor        *security.Redactor
}

// NewCLIExecutor constructs a CLIExecutor with default binary names when omitted.
func NewCLIExecutor(workerBin, validatorBin string, redactor *security.Redactor) *CLIExecutor {
	if strings.TrimSpace(workerBin) == "" {
		workerBin = "mc-worker"
	}
	if strings.TrimSpace(validatorBin) == "" {
		validatorBin = "mc-validator"
	}
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}
	return &CLIExecutor{
		WorkerBinary:    workerBin,
		ValidatorBinary: validatorBin,
		Redactor:        redactor,
	}
}

// RunWorkerDiscover invokes mc-worker discover and streams NDJSON stdout events.
func (e *CLIExecutor) RunWorkerDiscover(ctx context.Context, req WorkerDiscoverReq) (*SubprocessResult, error) {
	args := []string{
		"discover",
		"--config", req.ConfigPath,
		"--run-id", req.RunID,
		"--out", req.OutPath,
	}
	if req.BaseDir != "" {
		args = append(args, "--base-dir", req.BaseDir)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return e.execNDJSON(ctx, e.WorkerBinary, args, req.BaseDir, "worker", req.RunID, 0, timeout, req.OnEvent)
}

// RunValidator invokes mc-validator run and streams NDJSON stdout events.
func (e *CLIExecutor) RunValidator(ctx context.Context, req ValidatorRunReq) (*SubprocessResult, error) {
	args := []string{
		"run",
		"--config", req.ConfigPath,
		"--plan", req.PlanPath,
		"--target-dir", req.TargetDir,
		"--run-id", req.RunID,
		"--iteration", fmt.Sprintf("%d", req.Iteration),
		"--out", req.OutPath,
	}
	if req.BaseDir != "" {
		args = append(args, "--base-dir", req.BaseDir)
	}
	if req.CommitSHA != "" {
		args = append(args, "--commit-sha", req.CommitSHA)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	return e.execNDJSON(ctx, e.ValidatorBinary, args, req.BaseDir, "validator", req.RunID, req.Iteration, timeout, req.OnEvent)
}

func (e *CLIExecutor) execNDJSON(
	ctx context.Context,
	binary string,
	args []string,
	workDir string,
	component string,
	runID string,
	iteration int,
	timeout time.Duration,
	onEvent func(ev ipc.NDJSONEvent),
) (*SubprocessResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, binary, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Stdin = nil
	cmd.Env = allowedSubprocessEnv()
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
		return nil, fmt.Errorf("stdout pipe for %s: %w", binary, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("stderr pipe for %s: %w", binary, err)
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", binary, err)
	}

	var (
		wg          sync.WaitGroup
		stderrMu    sync.Mutex
		stderrLines []string
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stdoutPipe)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for sc.Scan() {
			rawLine := sc.Bytes()
			ev, decErr := ipc.DecodeLine(rawLine)
			if decErr != nil {
				if onEvent != nil {
					onEvent(ipc.NDJSONEvent{
						Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
						Level:     "info",
						Component: component,
						Event:     "log.line",
						RunID:     runID,
						Iteration: iteration,
						Data: map[string]any{
							"source": component,
							"line":   e.Redactor.RedactString(string(rawLine)),
						},
					})
				}
				continue
			}
			ev.Data = e.Redactor.RedactMap(ev.Data)
			if onEvent != nil {
				onEvent(*ev)
			}
		}
	}()

	go func() {
		defer wg.Done()
		readTailLines(stderrPipe, 50, func(line string) {
			red := e.Redactor.RedactString(line)
			stderrMu.Lock()
			stderrLines = append(stderrLines, red)
			if len(stderrLines) > 50 {
				stderrLines = stderrLines[len(stderrLines)-50:]
			}
			stderrMu.Unlock()
		})
	}()

	wg.Wait()
	waitErr := cmd.Wait()
	durMS := time.Since(start).Milliseconds()

	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	exitCode := ipc.ExitOK
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if timedOut {
			exitCode = ipc.ExitTimeout
		} else {
			exitCode = ipc.ExitInternalError
		}
	}

	return &SubprocessResult{
		ExitCode:   exitCode,
		TimedOut:   timedOut,
		StderrTail: strings.Join(stderrLines, "\n"),
		DurationMS: durMS,
	}, waitErr
}

func readTailLines(r io.Reader, _ int, fn func(string)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for sc.Scan() {
		fn(sc.Text())
	}
}

func allowedSubprocessEnv() []string {
	allow := []string{
		"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR",
		"GOPATH", "GOMODCACHE", "GOCACHE",
		"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG",
		"TESTCONTAINERS_RYUK_DISABLED", "TESTCONTAINERS_RYUK_CONTAINER_PRIVILEGED",
	}
	env := make([]string, 0, len(allow)+1)
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "TERM=dumb")
	return env
}
