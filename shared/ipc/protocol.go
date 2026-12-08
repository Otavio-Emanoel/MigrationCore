package ipc

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// Deterministic subprocess exit codes specified in docs/01-architecture.md Section 4.1.
const (
	ExitOK               = 0
	ExitInternalError    = 1
	ExitParityFailed     = 2
	ExitConfigError      = 10
	ExitDiscoveryError   = 11
	ExitInfraError       = 12
	ExitCompileGateError = 13
	ExitTimeout          = 14
)

// NDJSONEvent is the single-line stdout envelope exchanged between mc-worker / mc-validator and mc-server.
type NDJSONEvent struct {
	Timestamp string         `json:"ts"`
	Level     string         `json:"level"`
	Component string         `json:"component"`
	Event     string         `json:"event"`
	RunID     string         `json:"run_id"`
	Iteration int            `json:"iteration"`
	Data      map[string]any `json:"data"`
}

// Emitter writes thread-safe single-line NDJSON events to an output writer.
type Emitter struct {
	mu        sync.Mutex
	w         io.Writer
	component string
	runID     string
	iteration int
}

// NewEmitter constructs an NDJSON event emitter for component ("worker" or "validator").
func NewEmitter(w io.Writer, component, runID string, iteration int) *Emitter {
	return &Emitter{
		w:         w,
		component: component,
		runID:     runID,
		iteration: iteration,
	}
}

// Emit writes one NDJSON line atomically under the emitter mutex.
func (e *Emitter) Emit(level, event string, data map[string]any) error {
	if e == nil || e.w == nil {
		return nil
	}
	if data == nil {
		data = map[string]any{}
	}
	env := NDJSONEvent{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Level:     level,
		Component: e.component,
		Event:     event,
		RunID:     e.runID,
		Iteration: e.iteration,
		Data:      data,
	}
	line, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal ndjson event %s: %w", event, err)
	}
	line = append(line, '\n')

	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.w.Write(line); err != nil {
		return fmt.Errorf("write ndjson event %s: %w", event, err)
	}
	return nil
}

// EmitProgress emits a stage.progress event.
func (e *Emitter) EmitProgress(stage, message string, percent int) error {
	return e.Emit("info", "stage.progress", map[string]any{
		"stage":   stage,
		"message": message,
		"percent": percent,
	})
}

// EmitCaseCompleted emits a case.completed event.
func (e *Emitter) EmitCaseCompleted(caseID string, passed, blocking bool, durationMS int64) error {
	level := "info"
	if !passed && blocking {
		level = "warn"
	}
	return e.Emit(level, "case.completed", map[string]any{
		"case_id":     caseID,
		"passed":      passed,
		"blocking":    blocking,
		"duration_ms": durationMS,
	})
}

// EmitLog emits a log.line event.
func (e *Emitter) EmitLog(level, source, line string) error {
	return e.Emit(level, "log.line", map[string]any{
		"source": source,
		"line":   line,
	})
}

// EmitArtifactWritten emits an artifact.written event with path and SHA-256 checksum.
func (e *Emitter) EmitArtifactWritten(path, sha256Digest string) error {
	return e.Emit("info", "artifact.written", map[string]any{
		"path":   path,
		"sha256": sha256Digest,
	})
}

// DecodeLine parses one NDJSON line emitted by mc-worker or mc-validator.
func DecodeLine(line []byte) (*NDJSONEvent, error) {
	var ev NDJSONEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, fmt.Errorf("decode ndjson event: %w", err)
	}
	if ev.Event == "" || ev.Component == "" {
		return nil, fmt.Errorf("ndjson event missing required fields (component/event)")
	}
	return &ev, nil
}
