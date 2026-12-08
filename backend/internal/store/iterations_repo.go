package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CreateIterationWithCases atomically persists an iteration and all of its differential test case results.
func (s *Store) CreateIterationWithCases(ctx context.Context, iter Iteration, cases []TestCaseResult) (int64, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin iteration tx: %w", err)
	}
	defer tx.Rollback()

	dimJSON := iter.DimensionScoresJSON
	if dimJSON == "" {
		dimJSON = "{}"
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO iterations (
			run_id, iteration_number, commit_sha, status, parity_score,
			total_cases, passed_cases, failed_cases, blocking_mismatches,
			dimension_scores_json, report_path, duration_ms, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		iter.RunID, iter.IterationNumber, iter.CommitSHA, iter.Status, iter.ParityScore,
		iter.TotalCases, iter.PassedCases, iter.FailedCases, iter.BlockingMismatches,
		dimJSON, iter.ReportPath, iter.DurationMS, formatTime(iter.CreatedAt),
	)
	if err != nil {
		return 0, fmt.Errorf("insert iteration %d for run %s: %w", iter.IterationNumber, iter.RunID, err)
	}

	iterID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read iteration id: %w", err)
	}

	if len(cases) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO test_case_results (
				iteration_id, run_id, case_id, case_name, method, path,
				passed, blocking, case_score, legacy_status, target_status,
				legacy_latency_ms, target_latency_ms, diff_summary_json, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return 0, fmt.Errorf("prepare case insert: %w", err)
		}
		defer stmt.Close()

		for _, tc := range cases {
			passedInt := 0
			if tc.Passed {
				passedInt = 1
			}
			blockingInt := 0
			if tc.Blocking {
				blockingInt = 1
			}
			diffJSON := tc.DiffSummaryJSON
			if diffJSON == "" {
				diffJSON = "{}"
			}
			if _, err := stmt.ExecContext(ctx,
				iterID, iter.RunID, tc.CaseID, tc.CaseName, tc.Method, tc.Path,
				passedInt, blockingInt, tc.CaseScore, tc.LegacyStatus, tc.TargetStatus,
				tc.LegacyLatencyMS, tc.TargetLatencyMS, diffJSON, formatTime(tc.CreatedAt),
			); err != nil {
				return 0, fmt.Errorf("insert test case %s: %w", tc.CaseID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit iteration tx: %w", err)
	}
	return iterID, nil
}

// GetIteration retrieves a single iteration by run ID and iteration number.
func (s *Store) GetIteration(ctx context.Context, runID string, iterationNumber int) (*Iteration, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT
			id, run_id, iteration_number, commit_sha, status, parity_score,
			total_cases, passed_cases, failed_cases, blocking_mismatches,
			dimension_scores_json, report_path, duration_ms, created_at
		FROM iterations
		WHERE run_id = ? AND iteration_number = ?`, runID, iterationNumber)

	var it Iteration
	var createdStr string
	err := row.Scan(
		&it.ID, &it.RunID, &it.IterationNumber, &it.CommitSHA, &it.Status, &it.ParityScore,
		&it.TotalCases, &it.PassedCases, &it.FailedCases, &it.BlockingMismatches,
		&it.DimensionScoresJSON, &it.ReportPath, &it.DurationMS, &createdStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get iteration %s#%d: %w", runID, iterationNumber, err)
	}
	t, err := parseTime(createdStr)
	if err != nil {
		return nil, fmt.Errorf("parse iteration created_at: %w", err)
	}
	it.CreatedAt = t
	return &it, nil
}

// ListIterations returns all iterations for a run ordered newest-first.
func (s *Store) ListIterations(ctx context.Context, runID string) ([]Iteration, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT
			id, run_id, iteration_number, commit_sha, status, parity_score,
			total_cases, passed_cases, failed_cases, blocking_mismatches,
			dimension_scores_json, report_path, duration_ms, created_at
		FROM iterations
		WHERE run_id = ?
		ORDER BY iteration_number DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("list iterations for %s: %w", runID, err)
	}
	defer rows.Close()

	var out []Iteration
	for rows.Next() {
		var it Iteration
		var createdStr string
		if err := rows.Scan(
			&it.ID, &it.RunID, &it.IterationNumber, &it.CommitSHA, &it.Status, &it.ParityScore,
			&it.TotalCases, &it.PassedCases, &it.FailedCases, &it.BlockingMismatches,
			&it.DimensionScoresJSON, &it.ReportPath, &it.DurationMS, &createdStr,
		); err != nil {
			return nil, fmt.Errorf("scan iteration: %w", err)
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse iteration created_at: %w", err)
		}
		it.CreatedAt = t
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate iterations: %w", err)
	}
	return out, nil
}

// ListCaseResults returns test case outcomes for an iteration ordered with failures and blocking cases first.
func (s *Store) ListCaseResults(ctx context.Context, iterationID int64) ([]TestCaseResult, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT
			id, iteration_id, run_id, case_id, case_name, method, path,
			passed, blocking, case_score, legacy_status, target_status,
			legacy_latency_ms, target_latency_ms, diff_summary_json, created_at
		FROM test_case_results
		WHERE iteration_id = ?
		ORDER BY passed ASC, blocking DESC, id ASC`, iterationID)
	if err != nil {
		return nil, fmt.Errorf("list case results for iteration %d: %w", iterationID, err)
	}
	defer rows.Close()

	var out []TestCaseResult
	for rows.Next() {
		var tc TestCaseResult
		var passedInt, blockingInt int
		var legacyStatus, targetStatus sql.NullInt64
		var legacyLat, targetLat sql.NullFloat64
		var createdStr string

		if err := rows.Scan(
			&tc.ID, &tc.IterationID, &tc.RunID, &tc.CaseID, &tc.CaseName, &tc.Method, &tc.Path,
			&passedInt, &blockingInt, &tc.CaseScore, &legacyStatus, &targetStatus,
			&legacyLat, &targetLat, &tc.DiffSummaryJSON, &createdStr,
		); err != nil {
			return nil, fmt.Errorf("scan case result: %w", err)
		}
		tc.Passed = passedInt == 1
		tc.Blocking = blockingInt == 1
		if legacyStatus.Valid {
			v := int(legacyStatus.Int64)
			tc.LegacyStatus = &v
		}
		if targetStatus.Valid {
			v := int(targetStatus.Int64)
			tc.TargetStatus = &v
		}
		if legacyLat.Valid {
			v := legacyLat.Float64
			tc.LegacyLatencyMS = &v
		}
		if targetLat.Valid {
			v := targetLat.Float64
			tc.TargetLatencyMS = &v
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse case created_at: %w", err)
		}
		tc.CreatedAt = t
		out = append(out, tc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate case results: %w", err)
	}
	return out, nil
}
