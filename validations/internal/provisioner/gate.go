package provisioner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/shared/ipc"
)

// CompileGateError indicates the target compile/test gate failed prior to container provisioning.
type CompileGateError struct {
	Command  string
	ExitCode int
	Output   string
}

func (e *CompileGateError) Error() string {
	return fmt.Sprintf("compile gate %q failed (exit %d): %s", e.Command, e.ExitCode, tailText(e.Output, 600))
}

var forbiddenShellTokens = []string{";", "&&", "||", "|", "`", "$(", ">", "<", "\n", "\r"}

// RunCompileGate executes command inside targetDir without a shell, using a process group
// so timeouts or cancellations terminate all child processes cleanly.
func RunCompileGate(ctx context.Context, targetDir, command string, timeout time.Duration, emitter *ipc.Emitter) error {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return nil
	}
	for _, tok := range forbiddenShellTokens {
		if strings.Contains(trimmed, tok) {
			return &CompileGateError{
				Command:  trimmed,
				ExitCode: ipc.ExitCompileGateError,
				Output:   fmt.Sprintf("forbidden shell token %q in compile_gate_command", tok),
			}
		}
	}

	parts := strings.Fields(trimmed)
	if len(parts) == 0 {
		return nil
	}

	if emitter != nil {
		_ = emitter.EmitProgress("compile_gate", fmt.Sprintf("Running fail-fast compile gate: %s", trimmed), 10)
	}

	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, parts[0], parts[1:]...)
	cmd.Dir = targetDir
	cmd.Stdin = nil
	cmd.Env = minimalBuildEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	outBytes, err := cmd.CombinedOutput()
	outStr := string(outBytes)

	if emitter != nil && outStr != "" {
		sc := bufio.NewScanner(strings.NewReader(outStr))
		for sc.Scan() {
			_ = emitter.EmitLog("info", "build", sc.Text())
		}
	}

	if err != nil {
		exitCode := 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		return &CompileGateError{
			Command:  trimmed,
			ExitCode: exitCode,
			Output:   outStr,
		}
	}

	return nil
}

func minimalBuildEnv() []string {
	allow := []string{"PATH", "HOME", "USER", "LANG", "TMPDIR", "GOPATH", "GOMODCACHE", "GOCACHE", "JAVA_HOME", "MAVEN_OPTS"}
	var env []string
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "TERM=dumb", "CGO_ENABLED=0", "GOWORK=off")
	return env
}

func tailText(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	return "..." + s[len(s)-maxChars:]
}
