package healer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

// AttemptInput provides all context required for one self-healing iteration.
type AttemptInput struct {
	Run             *store.Run
	Worktree        *sandbox.Worktree
	ArtifactsDir    string
	AttemptNumber   int
	FailureCategory string
	RawError        string
	Report          *contracts.ParityReport
	OnOutput        func(stream, line string)
}

// AttemptOutcome summarizes the result of a self-healing attempt.
type AttemptOutcome struct {
	Status             string
	RollbackReason     string
	ResultingCommitSHA string
	DiagnosticPath     string
	PromptPath         string
	PatchDiffPath      string
	FilesModified      []string
	LinesAdded         int
	LinesRemoved       int
	DurationMS         int64
	CLIExitCode        int
}

// Healer coordinates diagnostic sanitization, BYO-CLI execution, Tamper Guard verification,
// checkpoint commits, and rollback decisions.
type Healer struct {
	store    *store.Store
	cfg      *config.Config
	sandbox  *sandbox.Manager
	runner   AgentRunner
	redactor *security.Redactor
}

// NewHealer constructs a Healer service.
func NewHealer(st *store.Store, cfg *config.Config, sb *sandbox.Manager, runner AgentRunner, redactor *security.Redactor) *Healer {
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}
	if runner == nil {
		runner = NewCLIAdapter(cfg.AI, redactor)
	}
	return &Healer{
		store:    st,
		cfg:      cfg,
		sandbox:  sb,
		runner:   runner,
		redactor: redactor,
	}
}

// RunHealingAttempt executes one complete, sandboxed BYO-CLI healing attempt.
func (h *Healer) RunHealingAttempt(ctx context.Context, in AttemptInput) (*AttemptOutcome, error) {
	if in.Run == nil || in.Worktree == nil {
		return nil, fmt.Errorf("run and worktree are required")
	}

	prevAttempts, err := h.store.ListHealingAttempts(ctx, in.Run.ID)
	if err != nil {
		return nil, fmt.Errorf("list previous attempts: %w", err)
	}

	diagPayload, err := BuildDiagnosticPayload(
		in.Run,
		in.Report,
		in.FailureCategory,
		in.RawError,
		prevAttempts,
		h.cfg,
		h.redactor,
	)
	if err != nil {
		return nil, err
	}

	diagPath := filepath.Join(in.ArtifactsDir, fmt.Sprintf("diagnostic-payload-attempt-%d.json", in.AttemptNumber))
	if _, err := contracts.WriteAtomicJSON(diagPath, diagPayload); err != nil {
		return nil, fmt.Errorf("write diagnostic payload: %w", err)
	}

	promptText := RenderPromptMarkdown(diagPayload, diagPath)
	promptPath := filepath.Join(in.ArtifactsDir, fmt.Sprintf("prompt-attempt-%d.md", in.AttemptNumber))
	if err := os.WriteFile(promptPath, []byte(promptText), 0o600); err != nil {
		return nil, fmt.Errorf("write prompt file: %w", err)
	}

	now := time.Now().UTC()
	iterNum := max(in.Run.CurrentIteration, 1)
	if in.Report != nil {
		iterNum = in.Report.Iteration
	}

	if _, err := h.store.CreateHealingAttempt(ctx, store.HealingAttempt{
		RunID:             in.Run.ID,
		IterationNumber:   iterNum,
		AttemptNumber:     in.AttemptNumber,
		Provider:          h.cfg.AI.Provider,
		Model:             h.cfg.AI.Model,
		BaseCommitSHA:     in.Run.TargetBestSHA,
		Status:            "PREPARING",
		DiagnosticPath:    diagPath,
		FilesModifiedJSON: "[]",
		CreatedAt:         now,
	}); err != nil {
		return nil, err
	}

	// Ensure worktree is clean at TargetBestSHA before invoking AI CLI.
	if err := h.sandbox.RollbackTo(ctx, in.Worktree, in.Run.TargetBestSHA); err != nil {
		return nil, fmt.Errorf("reset worktree to best sha before healing: %w", err)
	}

	_ = h.store.UpdateHealingAttempt(ctx, store.HealingAttempt{
		RunID:         in.Run.ID,
		AttemptNumber: in.AttemptNumber,
		Status:        "RUNNING",
	})

	execRes, execErr := h.runner.Execute(ctx, ExecuteRequest{
		WorktreeDir:        in.Worktree.Path,
		DiagnosticJSONPath: diagPath,
		PromptFilePath:     promptPath,
		PromptText:         promptText,
		Timeout:            time.Duration(h.cfg.AI.TimeoutSeconds) * time.Second,
		OnOutput:           in.OnOutput,
	})

	fin := time.Now().UTC()
	outcome := &AttemptOutcome{
		DiagnosticPath: diagPath,
		PromptPath:     promptPath,
		FilesModified:  []string{},
	}
	if execRes != nil {
		outcome.DurationMS = execRes.DurationMS
		outcome.CLIExitCode = execRes.ExitCode
	}

	if execRes != nil && execRes.TimedOut {
		_ = h.sandbox.RollbackTo(context.Background(), in.Worktree, in.Run.TargetBestSHA)
		outcome.Status = "TIMED_OUT"
		outcome.RollbackReason = fmt.Sprintf("BYO-CLI timed out after %ds", h.cfg.AI.TimeoutSeconds)
		_ = h.persistOutcome(context.Background(), in.Run.ID, in.AttemptNumber, outcome, fin)
		return outcome, nil
	}

	if execErr != nil && (execRes == nil || execRes.ExitCode != 0) {
		_ = h.sandbox.RollbackTo(context.Background(), in.Worktree, in.Run.TargetBestSHA)
		outcome.Status = "FAILED"
		outcome.RollbackReason = h.redactor.RedactString(fmt.Sprintf("BYO-CLI exited with error: %v", execErr))
		_ = h.persistOutcome(context.Background(), in.Run.ID, in.AttemptNumber, outcome, fin)
		return outcome, nil
	}

	// Mandatory Tamper Guard inspection before accepting any edits.
	diffRep, guardErr := h.sandbox.InspectAndGuard(ctx, in.Worktree)
	if guardErr != nil {
		_ = h.sandbox.RollbackTo(context.Background(), in.Worktree, in.Run.TargetBestSHA)
		var pvErr *sandbox.PolicyViolationError
		if errors.As(guardErr, &pvErr) {
			outcome.Status = "POLICY_VIOLATION"
			outcome.RollbackReason = pvErr.Error()
		} else if errors.Is(guardErr, sandbox.ErrNoChangesProduced) {
			outcome.Status = "FAILED"
			outcome.RollbackReason = "no_changes_produced"
		} else {
			outcome.Status = "FAILED"
			outcome.RollbackReason = h.redactor.RedactString(guardErr.Error())
		}
		_ = h.persistOutcome(context.Background(), in.Run.ID, in.AttemptNumber, outcome, fin)
		return outcome, nil
	}

	patchPath := filepath.Join(in.ArtifactsDir, fmt.Sprintf("patch-attempt-%d.diff", in.AttemptNumber))
	if err := os.WriteFile(patchPath, []byte(h.redactor.RedactString(diffRep.UnifiedDiff)), 0o600); err != nil {
		return nil, fmt.Errorf("write patch diff: %w", err)
	}

	newSHA, err := h.sandbox.CommitCheckpoint(ctx, in.Worktree, in.AttemptNumber)
	if err != nil {
		_ = h.sandbox.RollbackTo(context.Background(), in.Worktree, in.Run.TargetBestSHA)
		return nil, fmt.Errorf("commit healing checkpoint: %w", err)
	}

	outcome.Status = "APPLIED"
	outcome.ResultingCommitSHA = newSHA
	outcome.PatchDiffPath = patchPath
	outcome.FilesModified = diffRep.FilesModified
	outcome.LinesAdded = diffRep.LinesAdded
	outcome.LinesRemoved = diffRep.LinesRemoved

	if err := h.persistOutcome(ctx, in.Run.ID, in.AttemptNumber, outcome, fin); err != nil {
		return nil, err
	}
	return outcome, nil
}

func (h *Healer) persistOutcome(ctx context.Context, runID string, attemptNum int, out *AttemptOutcome, fin time.Time) error {
	filesBytes, _ := json.Marshal(out.FilesModified)
	exitCode := out.CLIExitCode
	return h.store.UpdateHealingAttempt(ctx, store.HealingAttempt{
		RunID:              runID,
		AttemptNumber:      attemptNum,
		Status:             out.Status,
		ResultingCommitSHA: out.ResultingCommitSHA,
		RollbackReason:     out.RollbackReason,
		PatchDiffPath:      out.PatchDiffPath,
		FilesModifiedJSON:  string(filesBytes),
		LinesAdded:         out.LinesAdded,
		LinesRemoved:       out.LinesRemoved,
		DurationMS:         out.DurationMS,
		CLIExitCode:        &exitCode,
		FinishedAt:         &fin,
	})
}

// ShouldAcceptRevalidation implements docs/02-flows-and-diagrams.md Section 4.2:
// accepts a healed build if ParityScore improved, or stayed equal while reducing blocking mismatches.
func ShouldAcceptRevalidation(prevBestScore float64, prevBestBlocking int, newReport *contracts.ParityReport) (bool, string) {
	if newReport == nil {
		return false, "revalidation produced no parity report"
	}
	if newReport.Summary.Passed {
		return true, "parity threshold satisfied"
	}
	if newReport.Summary.ParityScore > prevBestScore {
		return true, fmt.Sprintf("parity score improved from %.2f to %.2f", prevBestScore, newReport.Summary.ParityScore)
	}
	if newReport.Summary.ParityScore == prevBestScore && newReport.Summary.BlockingMismatches < prevBestBlocking {
		return true, fmt.Sprintf("blocking mismatches reduced from %d to %d", prevBestBlocking, newReport.Summary.BlockingMismatches)
	}
	return false, fmt.Sprintf("parity regression or no improvement: new %.2f (blocking %d) vs best %.2f (blocking %d)",
		newReport.Summary.ParityScore, newReport.Summary.BlockingMismatches, prevBestScore, prevBestBlocking)
}
