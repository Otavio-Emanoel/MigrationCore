package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
	"github.com/migrationcore/migrationcore/validations/internal/comparator"
	"github.com/migrationcore/migrationcore/validations/internal/provisioner"
	"github.com/migrationcore/migrationcore/validations/internal/replayer"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "run" {
		fmt.Fprintln(stderr, "usage: mc-validator run --config <path> --plan <path> --target-dir <worktree> --run-id <uuid> --iteration <N> --out <path> [--base-dir <dir>] [--commit-sha <sha>]")
		return ipc.ExitConfigError
	}

	fs := flag.NewFlagSet("mc-validator run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "config.yaml", "path to config.yaml")
	planPath := fs.String("plan", "", "path to test-plan.json")
	targetDir := fs.String("target-dir", "", "path to isolated target git worktree")
	runID := fs.String("run-id", "", "UUID of the MigrationCore run")
	iteration := fs.Int("iteration", 1, "validation iteration number")
	outPath := fs.String("out", "", "atomic output path for parity-report.json")
	baseDir := fs.String("base-dir", "", "optional base directory for resolving relative repo paths")
	commitSHA := fs.String("commit-sha", "HEAD", "target commit SHA being validated")

	if err := fs.Parse(args[1:]); err != nil {
		return ipc.ExitConfigError
	}
	if strings.TrimSpace(*planPath) == "" || strings.TrimSpace(*runID) == "" || strings.TrimSpace(*outPath) == "" || *iteration < 1 {
		fmt.Fprintln(stderr, "missing or invalid required flags (--plan, --run-id, --out, --iteration >= 1)")
		return ipc.ExitConfigError
	}

	absCfg, err := filepath.Abs(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "resolve config path: %v\n", err)
		return ipc.ExitConfigError
	}
	resolvedBase := *baseDir
	if resolvedBase == "" {
		resolvedBase = filepath.Dir(absCfg)
	}

	cfg, _, _, err := config.Load(absCfg)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return ipc.ExitConfigError
	}

	plan, err := contracts.ReadJSON[contracts.TestPlan](*planPath)
	if err != nil {
		fmt.Fprintf(stderr, "read test-plan error: %v\n", err)
		return ipc.ExitConfigError
	}
	if err := plan.Validate(); err != nil {
		fmt.Fprintf(stderr, "invalid test-plan: %v\n", err)
		return ipc.ExitConfigError
	}

	norm, err := comparator.NewNormalizer(cfg.Normalization)
	if err != nil {
		fmt.Fprintf(stderr, "normalizer config error: %v\n", err)
		return ipc.ExitConfigError
	}

	emitter := ipc.NewEmitter(stdout, "validator", *runID, *iteration)

	globalTimeout := time.Duration(cfg.Validation.GlobalTimeoutSeconds) * time.Second
	if globalTimeout <= 0 {
		globalTimeout = 300 * time.Second
	}
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(sigCtx, globalTimeout)
	defer cancel()

	// Layer 1: Fail-fast compile/test gate on target worktree before Docker provisioning.
	effectiveTargetDir := *targetDir
	if effectiveTargetDir == "" {
		effectiveTargetDir = resolveRelative(resolvedBase, cfg.Target.RepoPath)
	}
	if err := provisioner.RunCompileGate(ctx, effectiveTargetDir, cfg.Target.CompileGateCommand, 120*time.Second, emitter); err != nil {
		fmt.Fprintf(stderr, "compile gate error: %v\n", err)
		var cgErr *provisioner.CompileGateError
		if errors.As(err, &cgErr) {
			return ipc.ExitCompileGateError
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return ipc.ExitTimeout
		}
		return ipc.ExitCompileGateError
	}

	startTime := time.Now()

	// Layer 2: Provision isolated twin environments (Legacy + Target + PostgreSQL + LocalStack + tflocal).
	env, err := provisioner.Provision(ctx, provisioner.ProvisionOptions{
		BaseDir:   resolvedBase,
		TargetDir: effectiveTargetDir,
		RunID:     *runID,
		Config:    cfg,
		Emitter:   emitter,
	})
	if err != nil {
		fmt.Fprintf(stderr, "provision error: %v\n", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return ipc.ExitTimeout
		}
		return ipc.ExitInfraError
	}
	defer func() {
		if tdErr := env.Teardown(context.Background()); tdErr != nil {
			fmt.Fprintf(stderr, "teardown warning: %v\n", tdErr)
		}
	}()

	report, err := ExecuteValidationPipeline(ctx, env, cfg, plan, norm, resolvedBase, *commitSHA, *iteration, emitter, startTime)
	if err != nil {
		fmt.Fprintf(stderr, "validation execution error: %v\n", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return ipc.ExitTimeout
		}
		return ipc.ExitInternalError
	}

	digest, err := contracts.WriteAtomicJSON(*outPath, report)
	if err != nil {
		fmt.Fprintf(stderr, "write parity-report error: %v\n", err)
		return ipc.ExitInternalError
	}
	if err := emitter.EmitArtifactWritten(*outPath, digest); err != nil {
		fmt.Fprintf(stderr, "emit artifact event error: %v\n", err)
		return ipc.ExitInternalError
	}

	if report.Summary.Passed {
		return ipc.ExitOK
	}
	return ipc.ExitParityFailed
}

// ExecuteValidationPipeline runs differential HTTP replay, side-effect probes, load scenarios,
// and Parity Score calculation against an active TwinEnvironment.
func ExecuteValidationPipeline(
	ctx context.Context,
	env *provisioner.TwinEnvironment,
	cfg *config.Config,
	plan *contracts.TestPlan,
	norm *comparator.Normalizer,
	baseDir string,
	commitSHA string,
	iteration int,
	emitter *ipc.Emitter,
	startTime time.Time,
) (*contracts.ParityReport, error) {
	lsRegion := cfg.Infrastructure.LocalStack.Region
	legCollector, err := comparator.NewTwinCollector(ctx, env.LegacyPostgresDSN, env.LegacyLocalStackURL, lsRegion)
	if err != nil {
		return nil, err
	}
	tgtCollector, err := comparator.NewTwinCollector(ctx, env.TargetPostgresDSN, env.LocalStackURL, lsRegion)
	if err != nil {
		return nil, err
	}

	rep := replayer.NewReplayer(cfg.Validation)
	evalInputs := make([]comparator.CaseEvaluationInput, 0, len(plan.Cases))

	for idx, tc := range plan.Cases {
		if emitter != nil {
			pct := 70 + ((idx * 20) / max(len(plan.Cases), 1))
			_ = emitter.EmitProgress("http_replay", fmt.Sprintf("Executing differential test case %s (%d/%d)", tc.ID, idx+1, len(plan.Cases)), pct)
		}

		if tc.ResetStateBefore && plan.Seed.ResetBetweenCases && len(tc.SideEffectProbes.PostgresTables) > 0 {
			if err := provisioner.ResetPostgresTables(ctx, env.LegacyPostgresDSN, tc.SideEffectProbes.PostgresTables, baseDir, plan.Seed.SQLFiles); err != nil {
				return nil, fmt.Errorf("reset legacy postgres before %s: %w", tc.ID, err)
			}
			if err := provisioner.ResetPostgresTables(ctx, env.TargetPostgresDSN, tc.SideEffectProbes.PostgresTables, baseDir, plan.Seed.SQLFiles); err != nil {
				return nil, fmt.Errorf("reset target postgres before %s: %w", tc.ID, err)
			}
		}

		legBefore, err := legCollector.Capture(ctx, tc.SideEffectProbes)
		if err != nil {
			return nil, fmt.Errorf("capture legacy before-snapshot for %s: %w", tc.ID, err)
		}
		tgtBefore, err := tgtCollector.Capture(ctx, tc.SideEffectProbes)
		if err != nil {
			return nil, fmt.Errorf("capture target before-snapshot for %s: %w", tc.ID, err)
		}

		caseStart := time.Now()
		ex, err := rep.ExecuteCase(ctx, env.LegacyURL, env.TargetURL, tc)
		if err != nil {
			return nil, err
		}
		caseDurMS := time.Since(caseStart).Milliseconds()

		legAfter, err := legCollector.Capture(ctx, tc.SideEffectProbes)
		if err != nil {
			return nil, fmt.Errorf("capture legacy after-snapshot for %s: %w", tc.ID, err)
		}
		tgtAfter, err := tgtCollector.Capture(ctx, tc.SideEffectProbes)
		if err != nil {
			return nil, fmt.Errorf("capture target after-snapshot for %s: %w", tc.ID, err)
		}

		var overrideIgnore []string
		if tc.NormalizationOverrides != nil {
			overrideIgnore = tc.NormalizationOverrides.IgnoreJSONPaths
		}

		httpDiff := norm.CompareHTTP(
			ex.Legacy.StatusCode, ex.Target.StatusCode,
			ex.Legacy.LatencyMS, ex.Target.LatencyMS,
			ex.Legacy.Headers, ex.Target.Headers,
			ex.Legacy.Body, ex.Target.Body,
			overrideIgnore,
		)
		seDiff := comparator.CompareSideEffects(tc.SideEffectProbes, legBefore, legAfter, tgtBefore, tgtAfter, norm)

		casePassed := httpDiff.Matched && seDiff.Postgres.Matched && seDiff.SQS.Matched && seDiff.S3.Matched && seDiff.DynamoDB.Matched
		if emitter != nil {
			_ = emitter.EmitCaseCompleted(tc.ID, casePassed, tc.Blocking, caseDurMS)
		}

		evalInputs = append(evalInputs, comparator.CaseEvaluationInput{
			Case:        tc,
			HTTP:        httpDiff,
			SideEffects: seDiff,
		})
	}

	if emitter != nil {
		_ = emitter.EmitProgress("scoring", "Running load scenarios and computing Parity Score", 95)
	}

	loadMetrics, err := rep.RunLoadScenarios(ctx, env.LegacyURL, env.TargetURL, plan.LoadScenarios, cfg.Validation.LoadProfile)
	if err != nil {
		return nil, err
	}

	legLogs, tgtLogs := env.LogsTail(ctx, 50)
	infraDiag := contracts.InfraDiagnostics{
		TFLocalApplied:        env.TFLocalApplied,
		TFLocalResourcesCount: env.TFLocalResourcesCount,
		LegacyLogsTail:        legLogs,
		TargetLogsTail:        tgtLogs,
	}

	return comparator.BuildParityReport(
		env.RunID,
		iteration,
		commitSHA,
		cfg,
		evalInputs,
		*loadMetrics,
		infraDiag,
		time.Since(startTime).Milliseconds(),
	)
}

func resolveRelative(baseDir, p string) string {
	if filepath.IsAbs(p) || baseDir == "" {
		return p
	}
	return filepath.Join(baseDir, p)
}
