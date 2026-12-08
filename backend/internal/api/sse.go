package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/store"
)

func (s *Server) handleRunEventsSSE(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, s.currentRedactor(), http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, s.currentRedactor(), http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeProblem(w, r, s.currentRedactor(), http.StatusInternalServerError, "STREAM_UNSUPPORTED",
			"Streaming unsupported", "Response writer does not support HTTP flushing")
		return
	}

	afterSeq, err := parseAfterSeq(r)
	if err != nil {
		writeProblem(w, r, s.currentRedactor(), http.StatusBadRequest, "INVALID_EVENT_CURSOR",
			"Invalid event sequence cursor", err.Error())
		return
	}

	// Subscribe to live EventBus before querying SQLite so events emitted during replay are never lost.
	bus := s.currentBus()
	liveCh, unsub := bus.Subscribe(r.Context(), runID)
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	lastSentSeq := afterSeq
	sawFinished := false

	const replayBatchSize = 500
	for {
		replayed, err := s.store.ListEventsAfter(r.Context(), runID, lastSentSeq, replayBatchSize)
		if err != nil {
			return
		}
		for _, ev := range replayed {
			if err := writeSSEFrame(w, flusher, ev.Seq, ev.RunID, ev.IterationNumber, ev.EventType, ev.PayloadJSON); err != nil {
				return
			}
			lastSentSeq = ev.Seq
			if ev.EventType == "run.finished" {
				sawFinished = true
			}
		}
		if len(replayed) < replayBatchSize {
			break
		}
	}

	if sawFinished {
		return
	}

	// If run already finished in SQLite and no run.finished event remains pending, end cleanly.
	if latestRun, err := s.store.GetRun(r.Context(), runID); err == nil {
		run = latestRun
	}
	if st, err := orchestrator.ParseState(run.Status); err == nil && st.IsTerminal() {
		tail, err := s.store.ListEventsAfter(r.Context(), runID, lastSentSeq, 10)
		if err == nil && len(tail) == 0 {
			return
		}
	}

	keepaliveInterval := s.sseKeepalive
	if keepaliveInterval <= 0 {
		keepaliveInterval = 15 * time.Second
	}
	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-liveCh:
			if !ok {
				return
			}
			if ev.Seq <= lastSentSeq {
				continue
			}
			if err := writeSSEFrame(w, flusher, ev.Seq, ev.RunID, ev.Iteration, ev.Type, ev.Payload); err != nil {
				return
			}
			lastSentSeq = ev.Seq
			if ev.Type == "run.finished" {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func parseAfterSeq(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("after_seq"))
	}
	if raw == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, fmt.Errorf("cursor %q must be a non-negative integer", raw)
	}
	return seq, nil
}

func writeSSEFrame(
	w http.ResponseWriter,
	flusher http.Flusher,
	seq int64,
	runID string,
	iteration int,
	eventType string,
	rawPayload string,
) error {
	payloadMap := make(map[string]any)
	if strings.TrimSpace(rawPayload) != "" {
		if err := json.Unmarshal([]byte(rawPayload), &payloadMap); err != nil {
			payloadMap = map[string]any{"raw": rawPayload}
		}
	}
	payloadMap["seq"] = seq
	if _, ok := payloadMap["run_id"]; !ok {
		payloadMap["run_id"] = runID
	}
	if _, ok := payloadMap["iteration"]; !ok {
		payloadMap["iteration"] = iteration
	}

	encoded, err := json.Marshal(payloadMap)
	if err != nil {
		return err
	}

	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", seq, eventType, encoded); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}
