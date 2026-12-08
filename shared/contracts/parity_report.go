package contracts

import (
	"fmt"
	"slices"
	"strings"
)

var (
	validReportStatuses  = []string{"PASSED", "FAILED", "COMPILE_ERROR", "INFRA_ERROR"}
	requiredDimensionSet = []string{"http", "postgres", "sqs", "s3", "dynamodb", "latency"}
)

// ParityReport mirrors docs/03-data-contracts.md Section 3 (output of mc-validator).
type ParityReport struct {
	SchemaVersion    string                    `json:"schema_version"`
	RunID            string                    `json:"run_id"`
	Iteration        int                       `json:"iteration"`
	CommitSHA        string                    `json:"commit_sha"`
	Status           string                    `json:"status"`
	Summary          ParitySummary             `json:"summary"`
	Dimensions       map[string]DimensionScore `json:"dimensions"`
	Cases            []CaseParityResult        `json:"cases"`
	LoadMetrics      LoadMetrics               `json:"load_metrics"`
	InfraDiagnostics InfraDiagnostics          `json:"infra_diagnostics"`
}

// ParitySummary holds global pass/fail metrics for an iteration.
type ParitySummary struct {
	ParityScore        float64 `json:"parity_score"`
	Passed             bool    `json:"passed"`
	TotalCases         int     `json:"total_cases"`
	PassedCases        int     `json:"passed_cases"`
	FailedCases        int     `json:"failed_cases"`
	BlockingMismatches int     `json:"blocking_mismatches"`
	DurationMS         int64   `json:"duration_ms"`
}

// DimensionScore reports weighted parity for one validation dimension.
type DimensionScore struct {
	Active               bool    `json:"active"`
	ConfiguredWeight     float64 `json:"configured_weight"`
	EffectiveWeight      float64 `json:"effective_weight"`
	RawScore             float64 `json:"raw_score"`
	WeightedContribution float64 `json:"weighted_contribution"`
	ChecksPassed         int     `json:"checks_passed"`
	ChecksTotal          int     `json:"checks_total"`
}

// CaseParityResult holds differential HTTP and side-effect results for one test case.
type CaseParityResult struct {
	CaseID      string            `json:"case_id"`
	CaseName    string            `json:"case_name"`
	Passed      bool              `json:"passed"`
	Blocking    bool              `json:"blocking"`
	CaseScore   float64           `json:"case_score"`
	HTTP        HTTPDiffResult    `json:"http"`
	SideEffects SideEffectsResult `json:"side_effects"`
}

// HTTPDiffResult records normalized HTTP comparison details between legacy and target.
type HTTPDiffResult struct {
	Matched          bool         `json:"matched"`
	LegacyStatus     int          `json:"legacy_status"`
	TargetStatus     int          `json:"target_status"`
	LegacyLatencyMS  float64      `json:"legacy_latency_ms"`
	TargetLatencyMS  float64      `json:"target_latency_ms"`
	LegacyBody       any          `json:"legacy_body"`
	TargetBody       any          `json:"target_body"`
	JSONDiffs        []JSONDiff   `json:"json_diffs"`
	HeaderDiffs      []HeaderDiff `json:"header_diffs"`
	NormalizedFields []string     `json:"normalized_fields"`
}

// JSONDiff describes one field-level mismatch after normalization.
type JSONDiff struct {
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	LegacyValue any    `json:"legacy_value"`
	TargetValue any    `json:"target_value"`
}

// HeaderDiff describes a whitelisted HTTP header mismatch.
type HeaderDiff struct {
	Header      string `json:"header"`
	LegacyValue string `json:"legacy_value"`
	TargetValue string `json:"target_value"`
}

// SideEffectsResult groups differential probe outcomes across PostgreSQL and LocalStack AWS services.
type SideEffectsResult struct {
	Postgres PostgresSideEffect `json:"postgres"`
	SQS      SQSSideEffect      `json:"sqs"`
	S3       S3SideEffect       `json:"s3"`
	DynamoDB DynamoDBSideEffect `json:"dynamodb"`
}

// PostgresSideEffect compares PostgreSQL table row mutations.
type PostgresSideEffect struct {
	Matched    bool                `json:"matched"`
	TableDiffs []PostgresTableDiff `json:"table_diffs"`
}

// PostgresTableDiff records row delta and column mismatches for one table.
type PostgresTableDiff struct {
	Table           string           `json:"table"`
	LegacyDeltaRows int              `json:"legacy_delta_rows"`
	TargetDeltaRows int              `json:"target_delta_rows"`
	RowMismatches   []map[string]any `json:"row_mismatches"`
}

// SQSSideEffect compares SQS queue deliveries and DLQ routing.
type SQSSideEffect struct {
	Matched    bool           `json:"matched"`
	QueueDiffs []SQSQueueDiff `json:"queue_diffs"`
}

// SQSQueueDiff describes an SQS queue vs DLQ parity check.
type SQSQueueDiff struct {
	Queue               string `json:"queue"`
	LegacyMessagesCount int    `json:"legacy_messages_count"`
	TargetMessagesCount int    `json:"target_messages_count"`
	DLQName             string `json:"dlq_name,omitempty"`
	TargetDLQCount      int    `json:"target_dlq_count"`
	Reason              string `json:"reason,omitempty"`
}

// S3SideEffect compares S3 object creation, metadata, and SHA-256 checksums.
type S3SideEffect struct {
	Matched     bool           `json:"matched"`
	BucketDiffs []S3BucketDiff `json:"bucket_diffs"`
}

// S3BucketDiff captures object count and content parity for one bucket.
type S3BucketDiff struct {
	Bucket             string `json:"bucket"`
	LegacyObjects      int    `json:"legacy_objects"`
	TargetObjects      int    `json:"target_objects"`
	ContentTypeMatched bool   `json:"content_type_matched"`
	SizeBytesDelta     int64  `json:"size_bytes_delta"`
	SHA256Matched      bool   `json:"sha256_matched"`
}

// DynamoDBSideEffect compares DynamoDB item mutations.
type DynamoDBSideEffect struct {
	Matched    bool                `json:"matched"`
	TableDiffs []DynamoDBTableDiff `json:"table_diffs"`
}

// DynamoDBTableDiff captures item count and attribute parity for one DynamoDB table.
type DynamoDBTableDiff struct {
	Table            string           `json:"table"`
	LegacyItemsDelta int              `json:"legacy_items_delta"`
	TargetItemsDelta int              `json:"target_items_delta"`
	ItemMismatches   []map[string]any `json:"item_mismatches"`
}

// LoadMetrics summarizes concurrent load-test latency and error-rate percentiles.
type LoadMetrics struct {
	Enabled            bool    `json:"enabled"`
	Passed             bool    `json:"passed"`
	LegacyP50MS        float64 `json:"legacy_p50_ms"`
	TargetP50MS        float64 `json:"target_p50_ms"`
	LegacyP95MS        float64 `json:"legacy_p95_ms"`
	TargetP95MS        float64 `json:"target_p95_ms"`
	LegacyP99MS        float64 `json:"legacy_p99_ms"`
	TargetP99MS        float64 `json:"target_p99_ms"`
	LegacyErrorRatePct float64 `json:"legacy_error_rate_pct"`
	TargetErrorRatePct float64 `json:"target_error_rate_pct"`
}

// InfraDiagnostics records tflocal apply status and tailed sanitized container logs.
type InfraDiagnostics struct {
	TFLocalApplied        bool     `json:"tflocal_applied"`
	TFLocalResourcesCount int      `json:"tflocal_resources_count"`
	LegacyLogsTail        []string `json:"legacy_logs_tail"`
	TargetLogsTail        []string `json:"target_logs_tail"`
}

// Validate enforces structural and enum invariants on ParityReport.
func (r *ParityReport) Validate() error {
	if r == nil {
		return fmt.Errorf("parity report is nil")
	}
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("parity report schema_version must be %q, got %q", SchemaVersion, r.SchemaVersion)
	}
	if strings.TrimSpace(r.RunID) == "" {
		return fmt.Errorf("parity report run_id must not be empty")
	}
	if r.Iteration < 1 {
		return fmt.Errorf("parity report iteration must be >= 1")
	}
	if !slices.Contains(validReportStatuses, r.Status) {
		return fmt.Errorf("parity report status invalid: %q", r.Status)
	}
	if r.Summary.ParityScore < 0 || r.Summary.ParityScore > 100 {
		return fmt.Errorf("parity report summary.parity_score out of range: %v", r.Summary.ParityScore)
	}
	for _, dim := range requiredDimensionSet {
		if _, ok := r.Dimensions[dim]; !ok {
			return fmt.Errorf("parity report missing required dimension %q", dim)
		}
	}
	if r.Cases == nil || r.InfraDiagnostics.LegacyLogsTail == nil || r.InfraDiagnostics.TargetLogsTail == nil {
		return fmt.Errorf("parity report cases and log tails must not be nil")
	}
	return nil
}
