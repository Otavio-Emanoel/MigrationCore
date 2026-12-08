package store

import (
	"errors"
	"time"
)

var (
	// ErrNotFound indicates the requested entity does not exist in SQLite.
	ErrNotFound = errors.New("record not found")
	// ErrConflict indicates a uniqueness or active-run conflict.
	ErrConflict = errors.New("record conflict")
)

// Run mirrors a row in the runs table (docs/01-architecture.md).
type Run struct {
	ID                 string     `json:"id"`
	ProjectName        string     `json:"project_name"`
	Status             string     `json:"status"`
	ConfigHash         string     `json:"config_hash"`
	ConfigSnapshotYAML string     `json:"config_snapshot_yaml"`
	LegacyPath         string     `json:"legacy_path"`
	TargetPath         string     `json:"target_path"`
	WorktreePath       string     `json:"worktree_path"`
	LegacyCommitSHA    string     `json:"legacy_commit_sha"`
	TargetBaseSHA      string     `json:"target_base_sha"`
	TargetBestSHA      string     `json:"target_best_sha"`
	TargetCurrentSHA   string     `json:"target_current_sha"`
	BestParityScore    float64    `json:"best_parity_score"`
	CurrentParityScore float64    `json:"current_parity_score"`
	CurrentIteration   int        `json:"current_iteration"`
	MaxHealingAttempts int        `json:"max_healing_attempts"`
	TestPlanPath       string     `json:"test_plan_path,omitempty"`
	ErrorCode          string     `json:"error_code,omitempty"`
	ErrorMessage       string     `json:"error_message,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
}

// ListRunsFilter parameterizes paginated run listing.
type ListRunsFilter struct {
	Status string
	Limit  int
	Offset int
}

// StateTransition mirrors a row in run_state_transitions.
type StateTransition struct {
	ID           int64     `json:"id"`
	RunID        string    `json:"run_id"`
	FromState    string    `json:"from_state"`
	ToState      string    `json:"to_state"`
	Reason       string    `json:"reason"`
	MetadataJSON string    `json:"metadata_json"`
	CreatedAt    time.Time `json:"created_at"`
}

// RecordTransitionInput encapsulates an atomic run transition + event log append.
type RecordTransitionInput struct {
	RunID        string
	FromState    string
	ToState      string
	Reason       string
	MetadataJSON string
	Iteration    int
	Terminal     bool
	ErrorCode    string
	ErrorMessage string
	EventLevel   string
	EventPayload string
	Timestamp    time.Time
}

// TransitionRecordResult returns persisted sequence and transition identifiers.
type TransitionRecordResult struct {
	TransitionID int64
	EventSeq     int64
	Timestamp    time.Time
}

// RunProgressUpdate updates mutable run progress pointers without changing state.
type RunProgressUpdate struct {
	RunID              string
	WorktreePath       *string
	LegacyCommitSHA    *string
	TargetBaseSHA      *string
	TargetBestSHA      *string
	TargetCurrentSHA   *string
	BestParityScore    *float64
	CurrentParityScore *float64
	CurrentIteration   *int
	TestPlanPath       *string
	UpdatedAt          time.Time
}

// Iteration mirrors a row in iterations.
type Iteration struct {
	ID                  int64     `json:"id"`
	RunID               string    `json:"run_id"`
	IterationNumber     int       `json:"iteration_number"`
	CommitSHA           string    `json:"commit_sha"`
	Status              string    `json:"status"`
	ParityScore         float64   `json:"parity_score"`
	TotalCases          int       `json:"total_cases"`
	PassedCases         int       `json:"passed_cases"`
	FailedCases         int       `json:"failed_cases"`
	BlockingMismatches  int       `json:"blocking_mismatches"`
	DimensionScoresJSON string    `json:"dimension_scores_json"`
	ReportPath          string    `json:"report_path"`
	DurationMS          int64     `json:"duration_ms"`
	CreatedAt           time.Time `json:"created_at"`
}

// TestCaseResult mirrors a row in test_case_results.
type TestCaseResult struct {
	ID              int64     `json:"id"`
	IterationID     int64     `json:"iteration_id"`
	RunID           string    `json:"run_id"`
	CaseID          string    `json:"case_id"`
	CaseName        string    `json:"case_name"`
	Method          string    `json:"method"`
	Path            string    `json:"path"`
	Passed          bool      `json:"passed"`
	Blocking        bool      `json:"blocking"`
	CaseScore       float64   `json:"case_score"`
	LegacyStatus    *int      `json:"legacy_status,omitempty"`
	TargetStatus    *int      `json:"target_status,omitempty"`
	LegacyLatencyMS *float64  `json:"legacy_latency_ms,omitempty"`
	TargetLatencyMS *float64  `json:"target_latency_ms,omitempty"`
	DiffSummaryJSON string    `json:"diff_summary_json"`
	CreatedAt       time.Time `json:"created_at"`
}

// HealingAttempt mirrors a row in healing_attempts.
type HealingAttempt struct {
	ID                 int64      `json:"id"`
	RunID              string     `json:"run_id"`
	IterationNumber    int        `json:"iteration_number"`
	AttemptNumber      int        `json:"attempt_number"`
	Provider           string     `json:"provider"`
	Model              string     `json:"model"`
	BaseCommitSHA      string     `json:"base_commit_sha"`
	ResultingCommitSHA string     `json:"resulting_commit_sha,omitempty"`
	Status             string     `json:"status"`
	RollbackReason     string     `json:"rollback_reason,omitempty"`
	DiagnosticPath     string     `json:"diagnostic_path"`
	PatchDiffPath      string     `json:"patch_diff_path,omitempty"`
	FilesModifiedJSON  string     `json:"files_modified_json"`
	LinesAdded         int        `json:"lines_added"`
	LinesRemoved       int        `json:"lines_removed"`
	DurationMS         int64      `json:"duration_ms"`
	CLIExitCode        *int       `json:"cli_exit_code,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
}

// RunEvent mirrors a row in run_events used for SSE Last-Event-ID replay.
type RunEvent struct {
	Seq             int64     `json:"seq"`
	RunID           string    `json:"run_id"`
	IterationNumber int       `json:"iteration_number"`
	EventType       string    `json:"event_type"`
	Level           string    `json:"level"`
	PayloadJSON     string    `json:"payload_json"`
	CreatedAt       time.Time `json:"created_at"`
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}
