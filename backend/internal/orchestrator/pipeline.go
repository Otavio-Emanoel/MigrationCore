package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/healer"
	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

// PipelineRunner drives an entire MigrationCore run through all 12 states using
// mc-worker, mc-validator, sandboxed git worktrees, and the BYO-CLI healer.
type PipelineRunner struct {
	machine  *Machine
	store    *store.Store
	cfg      *config.Config
	sandbox  *sandbox.Manager
	healer   *healer.Healer
	runner   healer.AgentRunner
	exec     SubprocessExecutor
	redactor *security.Redactor

	configPath string
	baseDir    string
}

// PipelineOptions bundles dependencies required to construct a PipelineRunner.
type PipelineOptions struct {
	Machine    *Machine
	Store      *store.Store
	Config     *config.Config
	ConfigPath string
	BaseDir    string
	Sandbox    *sandbox.Manager
	Healer     *healer.Healer
	Runner     healer.AgentRunner
	Executor   SubprocessExecutor
	Redactor   *security.Redactor
}

// NewPipelineRunner builds a PipelineRunner ready to execute runs end-to-end.
func NewPipelineRunner(opts PipelineOptions) *PipelineRunner {
	redactor := opts.Redactor
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}
	sb := opts.Sandbox
	if sb == nil && opts.Config != nil {
		sb = sandbox.NewManager(
			resolveBasePath(opts.BaseDir, opts.Config.Target.RepoPath),
			resolveBasePath(opts.BaseDir, opts.Config.Legacy.RepoPath),
			resolveBasePath(opts.BaseDir, opts.Config.Server.WorktreesDir),
			opts.Config.Security,
		)
	}
	runner := opts.Runner
	if runner == nil && opts.Config != nil {
		runner = healer.NewCLIAdapter(opts.Config.AI, redactor)
	}
	hl := opts.Healer
	if hl == nil && opts.Config != nil {
		hl = healer.NewHealer(opts.Store, opts.Config, sb, runner, redactor)
	}
	exec := opts.Executor
	if exec == nil {
		exec = NewCLIExecutor("", "", redactor)
	}
	return &PipelineRunner{
		machine:    opts.Machine,
		store:      opts.Store,
		cfg:        opts.Config,
		sandbox:    sb,
		healer:     hl,
		runner:     runner,
		exec:       exec,
		redactor:   redactor,
		configPath: opts.ConfigPath,
		baseDir:    opts.BaseDir,
	}
}

// Execute runs the full state machine lifecycle for an IDLE run until a terminal state
// (VERIFIED, FAILED, or CANCELLED) is reached.
func (p *PipelineRunner) Execute(ctx context.Context, runID string) error {
	run, err := p.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if State(run.Status) != StateIDLE {
		return fmt.Errorf("%w: pipeline requires IDLE run, got %s", ErrInvalidTransition, run.Status)
	}

	artifactsDir := filepath.Join(resolveBasePath(p.baseDir, p.cfg.Server.ArtifactsDir), runID)
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		return fmt.Errorf("create run artifacts dir: %w", err)
	}

	var wt *sandbox.Worktree
	defer func() {
		// Keep worktree on VERIFIED so user can inspect/export patches; remove on FAILED/CANCELLED.
		if wt == nil {
			return
		}
		latest, err := p.store.GetRun(context.Background(), runID)
		if err == nil && State(latest.Status) != StateVERIFIED {
			_ = p.sandbox.RemoveWorktree(context.Background(), wt)
		}
	}()

	// 1. PREFLIGHT
	if _, err := p.machine.Transition(ctx, runID, StatePREFLIGHT, TransitionOptions{Reason: "starting_preflight"}); err != nil {
		return err
	}

	var preflightErr error
	wt, preflightErr = p.runPreflight(ctx, runID)
	if preflightErr != nil {
		return p.failOrCancel(ctx, runID, "PREFLIGHT_FAILED", preflightErr)
	}

	// 2. DISCOVERING
	if _, err := p.machine.Transition(ctx, runID, StateDISCOVERING, TransitionOptions{Reason: "preflight_passed"}); err != nil {
		return err
	}
	planPath := filepath.Join(artifactsDir, "test-plan.json")
	if err := p.runDiscovery(ctx, runID, planPath); err != nil {
		return p.failOrCancel(ctx, runID, "DISCOVERY_FAILED", err)
	}

	// 3. PROVISIONING -> VALIDATING -> EVALUATING -> SELF-HEALING LOOP
	iteration := 1
	healingAttemptsUsed := 0
	lastAppliedAttempt := 0
	bestBlocking := 1 << 30
	var lastReport *contracts.ParityReport
	var lastFailCategory, lastRawError string

	for {
		if ctx.Err() != nil {
			return p.cancelRun(runID, "context_cancelled")
		}

		currentRun, err := p.store.GetRun(ctx, runID)
		if err != nil {
			return err
		}

		if _, err := p.machine.Transition(ctx, runID, StatePROVISIONING, TransitionOptions{
			Reason:    fmt.Sprintf("starting_iteration_%d", iteration),
			Iteration: iteration,
		}); err != nil {
			return err
		}

		reportPath := filepath.Join(artifactsDir, fmt.Sprintf("parity-report-iter-%d.json", iteration))
		validatingEntered := false

		valRes, valErr := p.exec.RunValidator(ctx, ValidatorRunReq{
			ConfigPath: p.configPath,
			BaseDir:    p.baseDir,
			PlanPath:   planPath,
			TargetDir:  wt.Path,
			RunID:      runID,
			Iteration:  iteration,
			CommitSHA:  currentRun.TargetCurrentSHA,
			OutPath:    reportPath,
			Timeout:    TimeoutFor(StateVALIDATING, p.cfg) + TimeoutFor(StatePROVISIONING, p.cfg),
			OnEvent: func(ev ipc.NDJSONEvent) {
				if !validatingEntered && isValidationStageEvent(ev) {
					validatingEntered = true
					_, _ = p.machine.Transition(ctx, runID, StateVALIDATING, TransitionOptions{
						Reason:    "twins_healthy",
						Iteration: iteration,
					})
				}
				p.forwardIPCEvent(ctx, runID, iteration, ev)
			},
		})

		if ctx.Err() != nil {
			return p.cancelRun(runID, "context_cancelled")
		}

		exitCode := ipc.ExitInternalError
		stderrTail := ""
		if valRes != nil {
			exitCode = valRes.ExitCode
			stderrTail = valRes.StderrTail
		}

		// Handle compile/infra failures (Exit 13 / Exit 12)
		if exitCode == ipc.ExitCompileGateError || exitCode == ipc.ExitInfraError {
			if lastAppliedAttempt > 0 {
				// Revert broken healing patch before trying next healing attempt or failing.
				_ = p.sandbox.RollbackTo(context.Background(), wt, currentRun.TargetBestSHA)
				_ = p.markAttemptRolledBack(context.Background(), runID, lastAppliedAttempt,
					fmt.Sprintf("revalidation failed with exit %d: %s", exitCode, p.redactor.RedactString(stderrTail)))
				lastAppliedAttempt = 0
			}

			if p.cfg.ShouldHealInfraErrors() && healingAttemptsUsed < currentRun.MaxHealingAttempts {
				lastReport = nil
				lastFailCategory = "compile_error"
				if exitCode == ipc.ExitInfraError {
					lastFailCategory = "infra_error"
				}
				lastRawError = stderrTail
				if _, err := p.machine.Transition(ctx, runID, StateHEALINGPREPARE, TransitionOptions{
					Reason:    lastFailCategory + "_healable",
					Iteration: iteration,
				}); err != nil {
					return err
				}
			} else {
				return p.failOrCancel(ctx, runID, fmt.Sprintf("VALIDATOR_EXIT_%d", exitCode),
					fmt.Errorf("mc-validator failed (exit %d): %s", exitCode, stderrTail))
			}
		} else if exitCode != ipc.ExitOK && exitCode != ipc.ExitParityFailed {
			return p.failOrCancel(ctx, runID, fmt.Sprintf("VALIDATOR_EXIT_%d", exitCode),
				fmt.Errorf("mc-validator error (exit %d, err=%v): %s", exitCode, valErr, stderrTail))
		} else {
			if !validatingEntered {
				if _, err := p.machine.Transition(ctx, runID, StateVALIDATING, TransitionOptions{
					Reason:    "validation_completed",
					Iteration: iteration,
				}); err != nil {
					return err
				}
			}

			report, err := contracts.ReadJSON[contracts.ParityReport](reportPath)
			if err != nil {
				return p.failOrCancel(ctx, runID, "INVALID_PARITY_REPORT", err)
			}
			if err := report.Validate(); err != nil {
				return p.failOrCancel(ctx, runID, "INVALID_PARITY_REPORT", err)
			}

			if err := p.persistIterationReport(ctx, runID, report, reportPath); err != nil {
				return err
			}

			if _, err := p.machine.Transition(ctx, runID, StateEVALUATING, TransitionOptions{
				Reason:    "parity_report_ready",
				Iteration: iteration,
			}); err != nil {
				return err
			}

			nextState, err := p.machine.EvaluateIteration(ctx, runID, EvaluationInput{
				IterationNumber:     iteration,
				CommitSHA:           report.CommitSHA,
				ParityScore:         report.Summary.ParityScore,
				BlockingMismatches:  report.Summary.BlockingMismatches,
				HealingAttemptsUsed: healingAttemptsUsed,
			})
			if err != nil {
				return err
			}

			if nextState == StateVERIFIED {
				return nil
			}
			if nextState == StateFAILED {
				return nil
			}
			if nextState == StateROLLINGBACK {
				refreshed, _ := p.store.GetRun(ctx, runID)
				bestSHA := currentRun.TargetBestSHA
				if refreshed != nil {
					bestSHA = refreshed.TargetBestSHA
				}
				if rbErr := p.sandbox.RollbackTo(ctx, wt, bestSHA); rbErr != nil {
					return p.failOrCancel(ctx, runID, "ROLLBACK_FAILED", rbErr)
				}
				if lastAppliedAttempt > 0 {
					_ = p.markAttemptRolledBack(ctx, runID, lastAppliedAttempt,
						fmt.Sprintf("parity regression: %.2f < %.2f", report.Summary.ParityScore, currentRun.BestParityScore))
					lastAppliedAttempt = 0
				}
				if healingAttemptsUsed < currentRun.MaxHealingAttempts {
					if _, err := p.machine.Transition(ctx, runID, StateHEALINGPREPARE, TransitionOptions{
						Reason:    "rollback_complete_retry_available",
						Iteration: iteration,
					}); err != nil {
						return err
					}
				} else {
					_, err := p.machine.Transition(ctx, runID, StateFAILED, TransitionOptions{
						Reason:       "rollback_complete_retries_exhausted",
						Iteration:    iteration,
						ErrorCode:    "MAX_HEALING_ATTEMPTS_EXHAUSTED",
						ErrorMessage: "parity regression rolled back and retry budget exhausted",
					})
					return err
				}
			} else {
				// HEALING_PREPARE: report improved or was iteration 1
				lastReport = report
				lastFailCategory = "parity_mismatch"
				lastRawError = ""
				if report.Summary.ParityScore >= currentRun.BestParityScore {
					bestBlocking = min(bestBlocking, report.Summary.BlockingMismatches)
				}
			}
		}

		// Execute Healing Loop Step (currently in HEALING_PREPARE)
		for {
			healingAttemptsUsed++
			attemptNum := healingAttemptsUsed

			latestRun, err := p.store.GetRun(ctx, runID)
			if err != nil {
				return err
			}

			p.emitCustomEvent(ctx, runID, iteration, "healing.started", "info", map[string]any{
				"run_id":         runID,
				"iteration":      iteration,
				"attempt_number": attemptNum,
				"provider":       p.cfg.AI.Provider,
				"model":          p.cfg.AI.Model,
			})

			if _, err := p.machine.Transition(ctx, runID, StateHEALINGRUNNING, TransitionOptions{
				Reason:    fmt.Sprintf("starting_healing_attempt_%d", attemptNum),
				Iteration: iteration,
			}); err != nil {
				return err
			}

			outcome, healErr := p.healer.RunHealingAttempt(ctx, healer.AttemptInput{
				Run:             latestRun,
				Worktree:        wt,
				ArtifactsDir:    artifactsDir,
				AttemptNumber:   attemptNum,
				FailureCategory: lastFailCategory,
				RawError:        lastRawError,
				Report:          lastReport,
				OnOutput: func(stream, line string) {
					p.emitCustomEvent(ctx, runID, iteration, "healing.output", "info", map[string]any{
						"run_id":         runID,
						"iteration":      iteration,
						"attempt_number": attemptNum,
						"stream":         stream,
						"line":           line,
					})
				},
			})
			if healErr != nil {
				return p.failOrCancel(ctx, runID, "HEALING_INTERNAL_ERROR", healErr)
			}

			p.emitCustomEvent(ctx, runID, iteration, "healing.completed", "info", map[string]any{
				"run_id":          runID,
				"iteration":       iteration,
				"attempt_number":  attemptNum,
				"status":          outcome.Status,
				"files_modified":  outcome.FilesModified,
				"lines_added":     outcome.LinesAdded,
				"lines_removed":   outcome.LinesRemoved,
				"rollback_reason": outcome.RollbackReason,
			})

			if outcome.Status == "APPLIED" {
				lastAppliedAttempt = attemptNum
				_ = p.store.UpdateRunProgress(ctx, store.RunProgressUpdate{
					RunID:            runID,
					TargetCurrentSHA: &outcome.ResultingCommitSHA,
					UpdatedAt:        time.Now().UTC(),
				})
				iteration++
				break // proceed to PROVISIONING for revalidation
			}

			// Policy violation, timeout, or failed CLI -> ROLLING_BACK
			if _, err := p.machine.Transition(ctx, runID, StateROLLINGBACK, TransitionOptions{
				Reason:    "healing_" + outcome.Status,
				Iteration: iteration,
			}); err != nil {
				return err
			}
			_ = p.sandbox.RollbackTo(context.Background(), wt, latestRun.TargetBestSHA)

			if healingAttemptsUsed >= latestRun.MaxHealingAttempts {
				_, err := p.machine.Transition(ctx, runID, StateFAILED, TransitionOptions{
					Reason:       "healing_failed_retries_exhausted",
					Iteration:    iteration,
					ErrorCode:    "HEALING_" + outcome.Status,
					ErrorMessage: outcome.RollbackReason,
				})
				return err
			}

			if _, err := p.machine.Transition(ctx, runID, StateHEALINGPREPARE, TransitionOptions{
				Reason:    "retrying_healing",
				Iteration: iteration,
			}); err != nil {
				return err
			}
		}
	}
}

func (p *PipelineRunner) runPreflight(ctx context.Context, runID string) (*sandbox.Worktree, error) {
	legacyRoot := resolveBasePath(p.baseDir, p.cfg.Legacy.RepoPath)
	targetRoot := resolveBasePath(p.baseDir, p.cfg.Target.RepoPath)

	legacySHA := "HEAD"
	if sha, err := p.sandbox.ResolveHeadSHA(ctx, legacyRoot); err == nil {
		legacySHA = sha
	}
	targetBaseSHA, err := p.sandbox.ResolveHeadSHA(ctx, targetRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve target HEAD SHA: %w", err)
	}

	wt, err := p.sandbox.CreateWorktree(ctx, runID, targetBaseSHA)
	if err != nil {
		return nil, err
	}

	if err := p.store.UpdateRunProgress(ctx, store.RunProgressUpdate{
		RunID:            runID,
		WorktreePath:     &wt.Path,
		LegacyCommitSHA:  &legacySHA,
		TargetBaseSHA:    &targetBaseSHA,
		TargetBestSHA:    &targetBaseSHA,
		TargetCurrentSHA: &targetBaseSHA,
		UpdatedAt:        time.Now().UTC(),
	}); err != nil {
		_ = p.sandbox.RemoveWorktree(context.Background(), wt)
		return nil, err
	}

	if p.cfg.EffectiveMaxHealingAttempts() > 0 && p.runner != nil {
		if _, err := p.runner.Preflight(ctx); err != nil {
			_ = p.sandbox.RemoveWorktree(context.Background(), wt)
			return nil, fmt.Errorf("AI CLI preflight failed: %w", err)
		}
	}

	return wt, nil
}

func (p *PipelineRunner) runDiscovery(ctx context.Context, runID, planPath string) error {
	res, err := p.exec.RunWorkerDiscover(ctx, WorkerDiscoverReq{
		ConfigPath: p.configPath,
		BaseDir:    p.baseDir,
		RunID:      runID,
		OutPath:    planPath,
		Timeout:    TimeoutFor(StateDISCOVERING, p.cfg),
		OnEvent: func(ev ipc.NDJSONEvent) {
			p.forwardIPCEvent(ctx, runID, 0, ev)
		},
	})
	if err != nil || (res != nil && res.ExitCode != ipc.ExitOK) {
		code := ipc.ExitInternalError
		stderr := ""
		if res != nil {
			code = res.ExitCode
			stderr = res.StderrTail
		}
		return fmt.Errorf("mc-worker failed (exit %d): %s", code, stderr)
	}

	plan, err := contracts.ReadJSON[contracts.TestPlan](planPath)
	if err != nil {
		return fmt.Errorf("read generated test-plan.json: %w", err)
	}
	if err := plan.Validate(); err != nil {
		return fmt.Errorf("invalid generated test-plan.json: %w", err)
	}

	return p.store.UpdateRunProgress(ctx, store.RunProgressUpdate{
		RunID:        runID,
		TestPlanPath: &planPath,
		UpdatedAt:    time.Now().UTC(),
	})
}

func (p *PipelineRunner) persistIterationReport(ctx context.Context, runID string, report *contracts.ParityReport, reportPath string) error {
	dimBytes, _ := json.Marshal(report.Dimensions)
	now := time.Now().UTC()

	cases := make([]store.TestCaseResult, 0, len(report.Cases))
	for _, c := range report.Cases {
		diffBytes, _ := json.Marshal(map[string]any{
			"json_diffs":   c.HTTP.JSONDiffs,
			"header_diffs": c.HTTP.HeaderDiffs,
			"side_effects": c.SideEffects,
		})
		legStatus := c.HTTP.LegacyStatus
		tgtStatus := c.HTTP.TargetStatus
		legLat := c.HTTP.LegacyLatencyMS
		tgtLat := c.HTTP.TargetLatencyMS
		cases = append(cases, store.TestCaseResult{
			CaseID:          c.CaseID,
			CaseName:        c.CaseName,
			Method:          "HTTP",
			Path:            c.CaseID,
			Passed:          c.Passed,
			Blocking:        c.Blocking,
			CaseScore:       c.CaseScore,
			LegacyStatus:    &legStatus,
			TargetStatus:    &tgtStatus,
			LegacyLatencyMS: &legLat,
			TargetLatencyMS: &tgtLat,
			DiffSummaryJSON: p.redactor.RedactString(string(diffBytes)),
			CreatedAt:       now,
		})
	}

	_, err := p.store.CreateIterationWithCases(ctx, store.Iteration{
		RunID:               runID,
		IterationNumber:     report.Iteration,
		CommitSHA:           report.CommitSHA,
		Status:              report.Status,
		ParityScore:         report.Summary.ParityScore,
		TotalCases:          report.Summary.TotalCases,
		PassedCases:         report.Summary.PassedCases,
		FailedCases:         report.Summary.FailedCases,
		BlockingMismatches:  report.Summary.BlockingMismatches,
		DimensionScoresJSON: string(dimBytes),
		ReportPath:          reportPath,
		DurationMS:          report.Summary.DurationMS,
		CreatedAt:           now,
	}, cases)
	if err != nil {
		return err
	}

	run, _ := p.store.GetRun(ctx, runID)
	best := report.Summary.ParityScore
	if run != nil && run.BestParityScore > best {
		best = run.BestParityScore
	}

	p.emitCustomEvent(ctx, runID, report.Iteration, "iteration.scored", "info", map[string]any{
		"run_id":              runID,
		"iteration":           report.Iteration,
		"parity_score":        report.Summary.ParityScore,
		"best_parity_score":   best,
		"passed":              report.Summary.Passed,
		"blocking_mismatches": report.Summary.BlockingMismatches,
	})
	return nil
}

func (p *PipelineRunner) markAttemptRolledBack(ctx context.Context, runID string, attemptNum int, reason string) error {
	fin := time.Now().UTC()
	return p.store.UpdateHealingAttempt(ctx, store.HealingAttempt{
		RunID:          runID,
		AttemptNumber:  attemptNum,
		Status:         "ROLLED_BACK",
		RollbackReason: p.redactor.RedactString(reason),
		FinishedAt:     &fin,
	})
}

func (p *PipelineRunner) forwardIPCEvent(ctx context.Context, runID string, iteration int, ev ipc.NDJSONEvent) {
	level := ev.Level
	if level == "" {
		level = "info"
	}
	p.emitCustomEvent(ctx, runID, iteration, ev.Event, level, ev.Data)
}

func (p *PipelineRunner) emitCustomEvent(ctx context.Context, runID string, iteration int, evType, level string, data map[string]any) {
	sanitized := p.redactor.RedactMap(data)
	if sanitized == nil {
		sanitized = map[string]any{}
	}
	sanitized["ts"] = time.Now().UTC().Format(time.RFC3339Nano)
	payloadBytes, _ := json.Marshal(sanitized)
	now := time.Now().UTC()

	seq, err := p.store.AppendEvent(ctx, store.RunEvent{
		RunID:           runID,
		IterationNumber: iteration,
		EventType:       evType,
		Level:           level,
		PayloadJSON:     string(payloadBytes),
		CreatedAt:       now,
	})
	if err != nil {
		return
	}
	p.machine.Bus().Publish(Event{
		Seq:       seq,
		RunID:     runID,
		Iteration: iteration,
		Type:      evType,
		Level:     level,
		Payload:   string(payloadBytes),
		CreatedAt: now,
	})
}

func (p *PipelineRunner) failOrCancel(ctx context.Context, runID, errCode string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return p.cancelRun(runID, "context_cancelled")
	}
	_, trErr := p.machine.Transition(context.Background(), runID, StateFAILED, TransitionOptions{
		Reason:       errCode,
		ErrorCode:    errCode,
		ErrorMessage: err.Error(),
	})
	if trErr != nil {
		return errors.Join(err, trErr)
	}
	return err
}

func (p *PipelineRunner) cancelRun(runID, reason string) error {
	_, err := p.machine.Cancel(context.Background(), runID, reason)
	return err
}

func isValidationStageEvent(ev ipc.NDJSONEvent) bool {
	if ev.Event == "case.completed" {
		return true
	}
	if ev.Event == "stage.progress" {
		stage, _ := ev.Data["stage"].(string)
		return stage == "http_replay" || stage == "side_effects" || stage == "scoring"
	}
	return false
}

func resolveBasePath(baseDir, p string) string {
	if filepath.IsAbs(p) || baseDir == "" {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(baseDir, p))
}
