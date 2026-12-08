package store

import (
	"context"
	"fmt"
)

// AppendEvent persists a run event and returns its monotonic sequence number for SSE replay.
func (s *Store) AppendEvent(ctx context.Context, ev RunEvent) (int64, error) {
	level := ev.Level
	if level == "" {
		level = "info"
	}
	payload := ev.PayloadJSON
	if payload == "" {
		payload = "{}"
	}

	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO run_events (run_id, iteration_number, event_type, level, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		ev.RunID, ev.IterationNumber, ev.EventType, level, payload, formatTime(ev.CreatedAt),
	)
	if err != nil {
		return 0, fmt.Errorf("append event %s for run %s: %w", ev.EventType, ev.RunID, err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read event seq: %w", err)
	}
	return seq, nil
}

// ListEventsAfter returns persisted events with seq > afterSeq ordered ascending for SSE Last-Event-ID replay.
func (s *Store) ListEventsAfter(ctx context.Context, runID string, afterSeq int64, limit int) ([]RunEvent, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT seq, run_id, iteration_number, event_type, level, payload_json, created_at
		FROM run_events
		WHERE run_id = ? AND seq > ?
		ORDER BY seq ASC
		LIMIT ?`, runID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list events for %s after %d: %w", runID, afterSeq, err)
	}
	defer rows.Close()

	var out []RunEvent
	for rows.Next() {
		var ev RunEvent
		var createdStr string
		if err := rows.Scan(
			&ev.Seq, &ev.RunID, &ev.IterationNumber, &ev.EventType, &ev.Level, &ev.PayloadJSON, &createdStr,
		); err != nil {
			return nil, fmt.Errorf("scan run event: %w", err)
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse event created_at: %w", err)
		}
		ev.CreatedAt = t
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate run events: %w", err)
	}
	return out, nil
}
