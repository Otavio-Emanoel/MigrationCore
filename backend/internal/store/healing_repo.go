package store

import (
	"context"
	"database/sql"
	"fmt"
)

// CreateHealingAttempt inserts a new self-healing attempt record and returns its row ID.
func (s *Store) CreateHealingAttempt(ctx context.Context, ha HealingAttempt) (int64, error) {
	filesJSON := ha.FilesModifiedJSON
	if filesJSON == "" {
		filesJSON = "[]"
	}
	var finishedAt any
	if ha.FinishedAt != nil {
		finishedAt = formatTime(*ha.FinishedAt)
	}

	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO healing_attempts (
			run_id, iteration_number, attempt_number, provider, model,
			base_commit_sha, resulting_commit_sha, status, rollback_reason,
			diagnostic_path, patch_diff_path, files_modified_json,
			lines_added, lines_removed, duration_ms, cli_exit_code,
			created_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ha.RunID, ha.IterationNumber, ha.AttemptNumber, ha.Provider, ha.Model,
		ha.BaseCommitSHA, nullStr(ha.ResultingCommitSHA), ha.Status, nullStr(ha.RollbackReason),
		ha.DiagnosticPath, nullStr(ha.PatchDiffPath), filesJSON,
		ha.LinesAdded, ha.LinesRemoved, ha.DurationMS, ha.CLIExitCode,
		formatTime(ha.CreatedAt), finishedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("insert healing attempt %s#%d: %w", ha.RunID, ha.AttemptNumber, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read healing attempt id: %w", err)
	}
	return id, nil
}

// UpdateHealingAttempt updates outcome fields of an existing healing attempt.
func (s *Store) UpdateHealingAttempt(ctx context.Context, ha HealingAttempt) error {
	filesJSON := ha.FilesModifiedJSON
	if filesJSON == "" {
		filesJSON = "[]"
	}
	var finishedAt any
	if ha.FinishedAt != nil {
		finishedAt = formatTime(*ha.FinishedAt)
	}

	res, err := s.writer.ExecContext(ctx, `
		UPDATE healing_attempts
		SET status = ?,
		    resulting_commit_sha = COALESCE(?, resulting_commit_sha),
		    rollback_reason = COALESCE(?, rollback_reason),
		    patch_diff_path = COALESCE(?, patch_diff_path),
		    files_modified_json = ?,
		    lines_added = ?,
		    lines_removed = ?,
		    duration_ms = ?,
		    cli_exit_code = COALESCE(?, cli_exit_code),
		    finished_at = COALESCE(?, finished_at)
		WHERE run_id = ? AND attempt_number = ?`,
		ha.Status,
		nullStr(ha.ResultingCommitSHA),
		nullStr(ha.RollbackReason),
		nullStr(ha.PatchDiffPath),
		filesJSON,
		ha.LinesAdded,
		ha.LinesRemoved,
		ha.DurationMS,
		ha.CLIExitCode,
		finishedAt,
		ha.RunID,
		ha.AttemptNumber,
	)
	if err != nil {
		return fmt.Errorf("update healing attempt %s#%d: %w", ha.RunID, ha.AttemptNumber, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check updated healing rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListHealingAttempts returns all healing attempts for a run ordered by attempt_number ascending.
func (s *Store) ListHealingAttempts(ctx context.Context, runID string) ([]HealingAttempt, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT
			id, run_id, iteration_number, attempt_number, provider, model,
			base_commit_sha, resulting_commit_sha, status, rollback_reason,
			diagnostic_path, patch_diff_path, files_modified_json,
			lines_added, lines_removed, duration_ms, cli_exit_code,
			created_at, finished_at
		FROM healing_attempts
		WHERE run_id = ?
		ORDER BY attempt_number ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("list healing attempts for %s: %w", runID, err)
	}
	defer rows.Close()

	var out []HealingAttempt
	for rows.Next() {
		var ha HealingAttempt
		var resCommit, rollbackReason, patchPath, finishedStr sql.NullString
		var exitCode sql.NullInt64
		var createdStr string

		if err := rows.Scan(
			&ha.ID, &ha.RunID, &ha.IterationNumber, &ha.AttemptNumber, &ha.Provider, &ha.Model,
			&ha.BaseCommitSHA, &resCommit, &ha.Status, &rollbackReason,
			&ha.DiagnosticPath, &patchPath, &ha.FilesModifiedJSON,
			&ha.LinesAdded, &ha.LinesRemoved, &ha.DurationMS, &exitCode,
			&createdStr, &finishedStr,
		); err != nil {
			return nil, fmt.Errorf("scan healing attempt: %w", err)
		}
		ha.ResultingCommitSHA = resCommit.String
		ha.RollbackReason = rollbackReason.String
		ha.PatchDiffPath = patchPath.String
		if exitCode.Valid {
			v := int(exitCode.Int64)
			ha.CLIExitCode = &v
		}
		var err error
		if ha.CreatedAt, err = parseTime(createdStr); err != nil {
			return nil, fmt.Errorf("parse healing created_at: %w", err)
		}
		if finishedStr.Valid && finishedStr.String != "" {
			ft, err := parseTime(finishedStr.String)
			if err != nil {
				return nil, fmt.Errorf("parse healing finished_at: %w", err)
			}
			ha.FinishedAt = &ft
		}
		out = append(out, ha)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate healing attempts: %w", err)
	}
	return out, nil
}
