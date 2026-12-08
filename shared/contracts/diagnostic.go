package contracts

import (
	"fmt"
	"slices"
	"strings"
)

var (
	validFailureCategories = []string{"compile_error", "infra_error", "parity_mismatch"}
	validSeverities        = []string{"blocking", "non_blocking"}
	validFailureDimensions = []string{"http", "postgres", "sqs", "s3", "dynamodb", "latency", "build", "terraform"}
)

// DiagnosticPayload mirrors docs/03-data-contracts.md Section 4 (input to BYO-CLI adapters).
type DiagnosticPayload struct {
	SchemaVersion       string                   `json:"schema_version"`
	RunID               string                   `json:"run_id"`
	Iteration           int                      `json:"iteration"`
	TargetWorktree      string                   `json:"target_worktree"`
	FailureCategory     string                   `json:"failure_category"`
	ParityScoreCurrent  float64                  `json:"parity_score_current"`
	ParityScoreBest     float64                  `json:"parity_score_best"`
	PreviousAttempts    []PreviousAttemptSummary `json:"previous_attempts"`
	PrioritizedFailures []PrioritizedFailure     `json:"prioritized_failures"`
	AgentConstraints    AgentConstraints         `json:"agent_constraints"`
}

// PreviousAttemptSummary informs the AI CLI of past patches and rollbacks to avoid blind loops.
type PreviousAttemptSummary struct {
	AttemptNumber  int     `json:"attempt_number"`
	CommitSHA      string  `json:"commit_sha"`
	Summary        string  `json:"summary"`
	Outcome        string  `json:"outcome"`
	RollbackReason *string `json:"rollback_reason"`
}

// PrioritizedFailure encapsulates one actionable mismatch with redacted runtime context.
type PrioritizedFailure struct {
	CaseID               string         `json:"case_id"`
	Severity             string         `json:"severity"`
	Dimension            string         `json:"dimension"`
	Request              map[string]any `json:"request"`
	LegacyObserved       map[string]any `json:"legacy_observed"`
	TargetObserved       map[string]any `json:"target_observed"`
	JSONDiff             []JSONDiff     `json:"json_diff"`
	SideEffectDiff       map[string]any `json:"side_effect_diff"`
	RedactedLogs         []string       `json:"redacted_logs"`
	SuspectedTargetFiles []string       `json:"suspected_target_files"`
}

// AgentConstraints communicates hard editing guardrails to the BYO-CLI prompt.
type AgentConstraints struct {
	AllowedPaths        []string `json:"allowed_paths"`
	ForbiddenPaths      []string `json:"forbidden_paths"`
	MaxFilesModified    int      `json:"max_files_modified"`
	MaxDiffLines        int      `json:"max_diff_lines"`
	VerificationCommand string   `json:"verification_command"`
}

// Validate enforces structural invariants on DiagnosticPayload.
func (d *DiagnosticPayload) Validate() error {
	if d == nil {
		return fmt.Errorf("diagnostic payload is nil")
	}
	if d.SchemaVersion != SchemaVersion {
		return fmt.Errorf("diagnostic payload schema_version must be %q, got %q", SchemaVersion, d.SchemaVersion)
	}
	if strings.TrimSpace(d.RunID) == "" || strings.TrimSpace(d.TargetWorktree) == "" {
		return fmt.Errorf("diagnostic payload run_id and target_worktree must not be empty")
	}
	if d.Iteration < 1 {
		return fmt.Errorf("diagnostic payload iteration must be >= 1")
	}
	if !slices.Contains(validFailureCategories, d.FailureCategory) {
		return fmt.Errorf("diagnostic payload failure_category invalid: %q", d.FailureCategory)
	}
	if d.PreviousAttempts == nil {
		return fmt.Errorf("diagnostic payload previous_attempts must not be nil")
	}
	if len(d.PrioritizedFailures) == 0 {
		return fmt.Errorf("diagnostic payload prioritized_failures must contain at least 1 failure")
	}
	for i, pf := range d.PrioritizedFailures {
		if !slices.Contains(validSeverities, pf.Severity) {
			return fmt.Errorf("prioritized_failures[%d].severity invalid: %q", i, pf.Severity)
		}
		if !slices.Contains(validFailureDimensions, pf.Dimension) {
			return fmt.Errorf("prioritized_failures[%d].dimension invalid: %q", i, pf.Dimension)
		}
		if pf.RedactedLogs == nil || pf.SuspectedTargetFiles == nil {
			return fmt.Errorf("prioritized_failures[%d] slices must not be nil", i)
		}
	}
	if d.AgentConstraints.AllowedPaths == nil || d.AgentConstraints.ForbiddenPaths == nil {
		return fmt.Errorf("diagnostic payload agent_constraints path slices must not be nil")
	}
	return nil
}
