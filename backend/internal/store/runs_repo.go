package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CreateRun inserts a new run row in SQLite.
func (s *Store) CreateRun(ctx context.Context, r Run) error {
	var finishedAt any
	if r.FinishedAt != nil {
		finishedAt = formatTime(*r.FinishedAt)
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO runs (
			id, project_name, status, config_hash, config_snapshot_yaml,
			legacy_path, target_path, worktree_path,
			legacy_commit_sha, target_base_sha, target_best_sha, target_current_sha,
			best_parity_score, current_parity_score, current_iteration, max_healing_attempts,
			test_plan_path, error_code, error_message, created_at, updated_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ProjectName, r.Status, r.ConfigHash, r.ConfigSnapshotYAML,
		r.LegacyPath, r.TargetPath, r.WorktreePath,
		r.LegacyCommitSHA, r.TargetBaseSHA, r.TargetBestSHA, r.TargetCurrentSHA,
		r.BestParityScore, r.CurrentParityScore, r.CurrentIteration, r.MaxHealingAttempts,
		nullStr(r.TestPlanPath), nullStr(r.ErrorCode), nullStr(r.ErrorMessage),
		formatTime(r.CreatedAt), formatTime(r.UpdatedAt), finishedAt,
	)
	if err != nil {
		return fmt.Errorf("insert run %s: %w", r.ID, err)
	}
	return nil
}

// GetRun retrieves a run by ID or returns ErrNotFound.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT
			id, project_name, status, config_hash, config_snapshot_yaml,
			legacy_path, target_path, worktree_path,
			legacy_commit_sha, target_base_sha, target_best_sha, target_current_sha,
			best_parity_score, current_parity_score, current_iteration, max_healing_attempts,
			test_plan_path, error_code, error_message, created_at, updated_at, finished_at
		FROM runs
		WHERE id = ?`, id)

	r, err := scanRun(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get run %s: %w", id, err)
	}
	return r, nil
}

// ListRuns returns paginated runs ordered from newest to oldest along with total count.
func (s *Store) ListRuns(ctx context.Context, filter ListRunsFilter) ([]Run, int, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := max(filter.Offset, 0)

	var args []any
	where := ""
	if strings.TrimSpace(filter.Status) != "" {
		where = "WHERE status = ?"
		args = append(args, filter.Status)
	}

	var total int
	countQuery := "SELECT COUNT(1) FROM runs " + where
	if err := s.reader.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count runs: %w", err)
	}

	query := `
		SELECT
			id, project_name, status, config_hash, config_snapshot_yaml,
			legacy_path, target_path, worktree_path,
			legacy_commit_sha, target_base_sha, target_best_sha, target_current_sha,
			best_parity_score, current_parity_score, current_iteration, max_healing_attempts,
			test_plan_path, error_code, error_message, created_at, updated_at, finished_at
		FROM runs ` + where + ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), limit, offset)

	rows, err := s.reader.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()

	var runs []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan run: %w", err)
		}
		runs = append(runs, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate runs: %w", err)
	}
	return runs, total, nil
}

// HasActiveRun checks whether projectName currently has any run in a non-terminal state.
func (s *Store) HasActiveRun(ctx context.Context, projectName string) (bool, string, error) {
	var activeID string
	err := s.reader.QueryRowContext(ctx, `
		SELECT id FROM runs
		WHERE project_name = ?
		  AND status NOT IN ('VERIFIED', 'FAILED', 'CANCELLED')
		LIMIT 1`, projectName).Scan(&activeID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("check active run: %w", err)
	}
	return true, activeID, nil
}

// RecordStateTransition atomically updates runs.status, appends to run_state_transitions,
// and writes the run.state_changed event into run_events.
func (s *Store) RecordStateTransition(ctx context.Context, in RecordTransitionInput) (*TransitionRecordResult, error) {
	ts := in.Timestamp.UTC()
	tsStr := formatTime(ts)
	metaJSON := in.MetadataJSON
	if metaJSON == "" {
		metaJSON = "{}"
	}
	level := in.EventLevel
	if level == "" {
		level = "info"
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin state transition tx: %w", err)
	}
	defer tx.Rollback()

	var finishedAt any
	if in.Terminal {
		finishedAt = tsStr
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE runs
		SET status = ?,
		    updated_at = ?,
		    finished_at = COALESCE(?, finished_at),
		    error_code = COALESCE(?, error_code),
		    error_message = COALESCE(?, error_message)
		WHERE id = ?`,
		in.ToState, tsStr, finishedAt, nullStr(in.ErrorCode), nullStr(in.ErrorMessage), in.RunID,
	)
	if err != nil {
		return nil, fmt.Errorf("update run status %s -> %s: %w", in.FromState, in.ToState, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("check updated run rows: %w", err)
	}
	if affected == 0 {
		return nil, ErrNotFound
	}

	trRes, err := tx.ExecContext(ctx, `
		INSERT INTO run_state_transitions (run_id, from_state, to_state, reason, metadata_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		in.RunID, in.FromState, in.ToState, in.Reason, metaJSON, tsStr,
	)
	if err != nil {
		return nil, fmt.Errorf("insert state transition: %w", err)
	}
	transID, err := trRes.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read transition id: %w", err)
	}

	evRes, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, iteration_number, event_type, level, payload_json, created_at)
		VALUES (?, ?, 'run.state_changed', ?, ?, ?)`,
		in.RunID, in.Iteration, level, in.EventPayload, tsStr,
	)
	if err != nil {
		return nil, fmt.Errorf("insert state_changed event: %w", err)
	}
	seq, err := evRes.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read event seq: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit state transition: %w", err)
	}

	return &TransitionRecordResult{
		TransitionID: transID,
		EventSeq:     seq,
		Timestamp:    ts,
	}, nil
}

// UpdateRunProgress updates mutable progress pointers on a run record.
func (s *Store) UpdateRunProgress(ctx context.Context, up RunProgressUpdate) error {
	var sets []string
	var args []any

	if up.WorktreePath != nil {
		sets = append(sets, "worktree_path = ?")
		args = append(args, *up.WorktreePath)
	}
	if up.LegacyCommitSHA != nil {
		sets = append(sets, "legacy_commit_sha = ?")
		args = append(args, *up.LegacyCommitSHA)
	}
	if up.TargetBaseSHA != nil {
		sets = append(sets, "target_base_sha = ?")
		args = append(args, *up.TargetBaseSHA)
	}
	if up.TargetBestSHA != nil {
		sets = append(sets, "target_best_sha = ?")
		args = append(args, *up.TargetBestSHA)
	}
	if up.TargetCurrentSHA != nil {
		sets = append(sets, "target_current_sha = ?")
		args = append(args, *up.TargetCurrentSHA)
	}
	if up.BestParityScore != nil {
		sets = append(sets, "best_parity_score = ?")
		args = append(args, *up.BestParityScore)
	}
	if up.CurrentParityScore != nil {
		sets = append(sets, "current_parity_score = ?")
		args = append(args, *up.CurrentParityScore)
	}
	if up.CurrentIteration != nil {
		sets = append(sets, "current_iteration = ?")
		args = append(args, *up.CurrentIteration)
	}
	if up.TestPlanPath != nil {
		sets = append(sets, "test_plan_path = ?")
		args = append(args, *up.TestPlanPath)
	}
	if len(sets) == 0 {
		return nil
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, formatTime(up.UpdatedAt), up.RunID)

	res, err := s.writer.ExecContext(ctx, "UPDATE runs SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		return fmt.Errorf("update run progress %s: %w", up.RunID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check updated rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListTransitions returns all recorded state transitions for runID in chronological order.
func (s *Store) ListTransitions(ctx context.Context, runID string) ([]StateTransition, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, run_id, from_state, to_state, reason, metadata_json, created_at
		FROM run_state_transitions
		WHERE run_id = ?
		ORDER BY id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("list transitions for %s: %w", runID, err)
	}
	defer rows.Close()

	var out []StateTransition
	for rows.Next() {
		var tr StateTransition
		var createdStr string
		if err := rows.Scan(&tr.ID, &tr.RunID, &tr.FromState, &tr.ToState, &tr.Reason, &tr.MetadataJSON, &createdStr); err != nil {
			return nil, fmt.Errorf("scan transition: %w", err)
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse transition timestamp: %w", err)
		}
		tr.CreatedAt = t
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transitions: %w", err)
	}
	return out, nil
}

// RecoverInterruptedRuns marks any non-terminal runs left over from a previous server crash/restart
// as FAILED with error_code SERVER_RESTARTED so new runs are never blocked by stale locks.
func (s *Store) RecoverInterruptedRuns(ctx context.Context, reason string) (int, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "mc-server restarted while run was in progress"
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, status, current_iteration, best_parity_score
		FROM runs
		WHERE status NOT IN ('VERIFIED', 'FAILED', 'CANCELLED')`)
	if err != nil {
		return 0, fmt.Errorf("query interrupted runs: %w", err)
	}

	type staleRun struct {
		id        string
		status    string
		iteration int
		bestScore float64
	}
	var stale []staleRun
	for rows.Next() {
		var sr staleRun
		if err := rows.Scan(&sr.id, &sr.status, &sr.iteration, &sr.bestScore); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan interrupted run: %w", err)
		}
		stale = append(stale, sr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate interrupted runs: %w", err)
	}
	_ = rows.Close()

	if len(stale) == 0 {
		return 0, nil
	}

	now := time.Now().UTC()
	tsStr := formatTime(now)
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin interrupted recovery tx: %w", err)
	}
	defer tx.Rollback()

	recovered := 0
	for _, sr := range stale {
		statePayload, _ := json.Marshal(map[string]any{
			"run_id":     sr.id,
			"iteration":  sr.iteration,
			"from_state": sr.status,
			"to_state":   "FAILED",
			"reason":     "server_restarted",
			"ts":         tsStr,
		})
		finPayload, _ := json.Marshal(map[string]any{
			"run_id":            sr.id,
			"final_status":      "FAILED",
			"best_parity_score": sr.bestScore,
			"total_iterations":  sr.iteration,
			"ts":                tsStr,
		})

		res, err := tx.ExecContext(ctx, `
			UPDATE runs
			SET status = 'FAILED',
			    updated_at = ?,
			    finished_at = COALESCE(finished_at, ?),
			    error_code = COALESCE(error_code, 'SERVER_RESTARTED'),
			    error_message = COALESCE(error_message, ?)
			WHERE id = ? AND status NOT IN ('VERIFIED', 'FAILED', 'CANCELLED')`,
			tsStr, tsStr, reason, sr.id,
		)
		if err != nil {
			return 0, fmt.Errorf("recover run %s: %w", sr.id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO run_state_transitions (run_id, from_state, to_state, reason, metadata_json, created_at)
			VALUES (?, ?, 'FAILED', 'server_restarted', '{}', ?)`,
			sr.id, sr.status, tsStr,
		); err != nil {
			return 0, fmt.Errorf("insert recovery transition for %s: %w", sr.id, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO run_events (run_id, iteration_number, event_type, level, payload_json, created_at)
			VALUES (?, ?, 'run.state_changed', 'error', ?, ?)`,
			sr.id, sr.iteration, string(statePayload), tsStr,
		); err != nil {
			return 0, fmt.Errorf("insert recovery state_changed event for %s: %w", sr.id, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO run_events (run_id, iteration_number, event_type, level, payload_json, created_at)
			VALUES (?, ?, 'run.finished', 'error', ?, ?)`,
			sr.id, sr.iteration, string(finPayload), tsStr,
		); err != nil {
			return 0, fmt.Errorf("insert recovery finished event for %s: %w", sr.id, err)
		}
		recovered++
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit interrupted recovery tx: %w", err)
	}
	return recovered, nil
}

// PruneTerminalRuns deletes the oldest terminal runs exceeding keepMax (ordered by created_at DESC)
// and returns the deleted Run records so callers can clean up on-disk artifact directories.
func (s *Store) PruneTerminalRuns(ctx context.Context, keepMax int) ([]Run, error) {
	if keepMax <= 0 {
		return nil, nil
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT
			id, project_name, status, config_hash, config_snapshot_yaml,
			legacy_path, target_path, worktree_path,
			legacy_commit_sha, target_base_sha, target_best_sha, target_current_sha,
			best_parity_score, current_parity_score, current_iteration, max_healing_attempts,
			test_plan_path, error_code, error_message, created_at, updated_at, finished_at
		FROM runs
		WHERE status IN ('VERIFIED', 'FAILED', 'CANCELLED')
		ORDER BY created_at DESC
		LIMIT -1 OFFSET ?`, keepMax)
	if err != nil {
		return nil, fmt.Errorf("query excess terminal runs: %w", err)
	}

	var toDelete []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan pruned run: %w", err)
		}
		toDelete = append(toDelete, *r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate pruned runs: %w", err)
	}
	_ = rows.Close()

	if len(toDelete) == 0 {
		return nil, nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin prune runs tx: %w", err)
	}
	defer tx.Rollback()

	for _, r := range toDelete {
		if _, err := tx.ExecContext(ctx, "DELETE FROM runs WHERE id = ?", r.ID); err != nil {
			return nil, fmt.Errorf("delete pruned run %s: %w", r.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit prune runs tx: %w", err)
	}
	return toDelete, nil
}

// DeleteRun removes a run and cascades deletion to transitions, iterations, cases, healing, and events.
func (s *Store) DeleteRun(ctx context.Context, runID string) error {
	res, err := s.writer.ExecContext(ctx, "DELETE FROM runs WHERE id = ?", runID)
	if err != nil {
		return fmt.Errorf("delete run %s: %w", runID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check deleted run rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRun(row rowScanner) (*Run, error) {
	var r Run
	var testPlanPath, errCode, errMsg, finishedStr sql.NullString
	var createdStr, updatedStr string

	err := row.Scan(
		&r.ID, &r.ProjectName, &r.Status, &r.ConfigHash, &r.ConfigSnapshotYAML,
		&r.LegacyPath, &r.TargetPath, &r.WorktreePath,
		&r.LegacyCommitSHA, &r.TargetBaseSHA, &r.TargetBestSHA, &r.TargetCurrentSHA,
		&r.BestParityScore, &r.CurrentParityScore, &r.CurrentIteration, &r.MaxHealingAttempts,
		&testPlanPath, &errCode, &errMsg, &createdStr, &updatedStr, &finishedStr,
	)
	if err != nil {
		return nil, err
	}

	r.TestPlanPath = testPlanPath.String
	r.ErrorCode = errCode.String
	r.ErrorMessage = errMsg.String

	var parseErr error
	if r.CreatedAt, parseErr = parseTime(createdStr); parseErr != nil {
		return nil, fmt.Errorf("parse created_at: %w", parseErr)
	}
	if r.UpdatedAt, parseErr = parseTime(updatedStr); parseErr != nil {
		return nil, fmt.Errorf("parse updated_at: %w", parseErr)
	}
	if finishedStr.Valid && finishedStr.String != "" {
		ft, err := parseTime(finishedStr.String)
		if err != nil {
			return nil, fmt.Errorf("parse finished_at: %w", err)
		}
		r.FinishedAt = &ft
	}
	return &r, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
