package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
)

var (
	// ErrInvalidTransition is returned when a state transition is disallowed by the state machine.
	ErrInvalidTransition = errors.New("invalid state transition")
	// ErrTerminalState is returned when attempting to transition out of VERIFIED, FAILED, or CANCELLED.
	ErrTerminalState = errors.New("run is already in a terminal state")
	// ErrActiveRunConflict is returned when creating a run while another run is active for the same project.
	ErrActiveRunConflict = errors.New("active run already exists for project")
)

// CreateRunInput holds the initial immutable metadata needed to register a run in IDLE.
type CreateRunInput struct {
	ConfigSnapshotYAML         string
	ConfigHash                 string
	WorktreePath               string
	LegacyCommitSHA            string
	TargetBaseSHA              string
	OverrideMaxHealingAttempts *int
}

// TransitionOptions parameterizes a state change.
type TransitionOptions struct {
	Reason       string
	Iteration    int
	Level        string
	ErrorCode    string
	ErrorMessage string
	Metadata     map[string]any
}

// TransitionResult summarizes the persisted transition and SSE sequence.
type TransitionResult struct {
	RunID        string
	From         State
	To           State
	TransitionID int64
	EventSeq     int64
	Timestamp    time.Time
}

// EvaluationInput carries the scoring outcome evaluated during EVALUATING.
type EvaluationInput struct {
	IterationNumber     int
	CommitSHA           string
	ParityScore         float64
	BlockingMismatches  int
	HealingAttemptsUsed int
}

// Machine enforces deterministic state transitions, SQLite persistence, secret redaction,
// and real-time event emission for MigrationCore runs.
type Machine struct {
	store    *store.Store
	cfg      *config.Config
	redactor *security.Redactor
	bus      *EventBus

	locksMu  sync.Mutex
	runLocks map[string]*sync.Mutex
}

// NewMachine constructs a state machine bound to the given store, config, redactor, and event bus.
func NewMachine(st *store.Store, cfg *config.Config, redactor *security.Redactor, bus *EventBus) *Machine {
	if bus == nil {
		bus = NewEventBus()
	}
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}
	return &Machine{
		store:    st,
		cfg:      cfg,
		redactor: redactor,
		bus:      bus,
		runLocks: make(map[string]*sync.Mutex),
	}
}

// Bus returns the internal EventBus used to stream events to SSE consumers.
func (m *Machine) Bus() *EventBus {
	return m.bus
}

func (m *Machine) lockForRun(runID string) *sync.Mutex {
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
	mu, ok := m.runLocks[runID]
	if !ok {
		mu = &sync.Mutex{}
		m.runLocks[runID] = mu
	}
	return mu
}

// CreateRun creates a new run in IDLE state after verifying no active run exists for the project.
func (m *Machine) CreateRun(ctx context.Context, in CreateRunInput) (*store.Run, error) {
	if m.cfg == nil {
		return nil, errors.New("orchestrator config is nil")
	}

	active, activeID, err := m.store.HasActiveRun(ctx, m.cfg.Project.Name)
	if err != nil {
		return nil, fmt.Errorf("check active run: %w", err)
	}
	if active {
		return nil, fmt.Errorf("%w: run %s is still active", ErrActiveRunConflict, activeID)
	}

	idObj, err := uuid.NewV7()
	if err != nil {
		idObj = uuid.New()
	}
	now := time.Now().UTC()

	maxHealing := m.cfg.EffectiveMaxHealingAttempts()
	if in.OverrideMaxHealingAttempts != nil {
		maxHealing = *in.OverrideMaxHealingAttempts
	}

	run := store.Run{
		ID:                 idObj.String(),
		ProjectName:        m.cfg.Project.Name,
		Status:             string(StateIDLE),
		ConfigHash:         in.ConfigHash,
		ConfigSnapshotYAML: in.ConfigSnapshotYAML,
		LegacyPath:         m.cfg.Legacy.RepoPath,
		TargetPath:         m.cfg.Target.RepoPath,
		WorktreePath:       in.WorktreePath,
		LegacyCommitSHA:    in.LegacyCommitSHA,
		TargetBaseSHA:      in.TargetBaseSHA,
		TargetBestSHA:      in.TargetBaseSHA,
		TargetCurrentSHA:   in.TargetBaseSHA,
		MaxHealingAttempts: maxHealing,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	if err := m.store.CreateRun(ctx, run); err != nil {
		return nil, err
	}

	payloadBytes, err := json.Marshal(map[string]any{
		"run_id":       run.ID,
		"project_name": run.ProjectName,
		"status":       run.Status,
		"ts":           now.Format(time.RFC3339Nano),
	})
	if err != nil {
		return nil, fmt.Errorf("marshal run.created payload: %w", err)
	}

	seq, err := m.store.AppendEvent(ctx, store.RunEvent{
		RunID:           run.ID,
		IterationNumber: 0,
		EventType:       "run.created",
		Level:           "info",
		PayloadJSON:     string(payloadBytes),
		CreatedAt:       now,
	})
	if err != nil {
		return nil, err
	}

	m.bus.Publish(Event{
		Seq:       seq,
		RunID:     run.ID,
		Iteration: 0,
		Type:      "run.created",
		Level:     "info",
		Payload:   string(payloadBytes),
		CreatedAt: now,
	})

	return &run, nil
}

// Transition validates and persists a state transition for runID, recording history
// and emitting run.state_changed (plus run.finished when entering a terminal state).
func (m *Machine) Transition(ctx context.Context, runID string, to State, opts TransitionOptions) (*TransitionResult, error) {
	mu := m.lockForRun(runID)
	mu.Lock()
	defer mu.Unlock()

	run, err := m.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}

	from, err := ParseState(run.Status)
	if err != nil {
		return nil, err
	}
	if from.IsTerminal() {
		return nil, fmt.Errorf("%w: %w (%s -> %s)", ErrInvalidTransition, ErrTerminalState, from, to)
	}
	if !CanTransition(from, to) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}

	now := time.Now().UTC()
	reason := m.redactor.RedactString(opts.Reason)
	if reason == "" {
		reason = fmt.Sprintf("transition_%s_to_%s", from, to)
	}
	errMsg := m.redactor.RedactString(opts.ErrorMessage)

	sanitizedMeta := m.redactor.RedactMap(opts.Metadata)
	if sanitizedMeta == nil {
		sanitizedMeta = map[string]any{}
	}
	metaBytes, err := json.Marshal(sanitizedMeta)
	if err != nil {
		return nil, fmt.Errorf("marshal transition metadata: %w", err)
	}

	level := opts.Level
	if level == "" {
		if to == StateFAILED || to == StateROLLINGBACK {
			level = "warn"
			if to == StateFAILED {
				level = "error"
			}
		} else {
			level = "info"
		}
	}

	iterNum := opts.Iteration
	if iterNum == 0 {
		iterNum = run.CurrentIteration
	}

	eventPayloadBytes, err := json.Marshal(map[string]any{
		"run_id":     runID,
		"iteration":  iterNum,
		"from_state": string(from),
		"to_state":   string(to),
		"reason":     reason,
		"metadata":   sanitizedMeta,
		"ts":         now.Format(time.RFC3339Nano),
	})
	if err != nil {
		return nil, fmt.Errorf("marshal state_changed payload: %w", err)
	}

	rec, err := m.store.RecordStateTransition(ctx, store.RecordTransitionInput{
		RunID:        runID,
		FromState:    string(from),
		ToState:      string(to),
		Reason:       reason,
		MetadataJSON: string(metaBytes),
		Iteration:    iterNum,
		Terminal:     to.IsTerminal(),
		ErrorCode:    opts.ErrorCode,
		ErrorMessage: errMsg,
		EventLevel:   level,
		EventPayload: string(eventPayloadBytes),
		Timestamp:    now,
	})
	if err != nil {
		return nil, err
	}

	m.bus.Publish(Event{
		Seq:       rec.EventSeq,
		RunID:     runID,
		Iteration: iterNum,
		Type:      "run.state_changed",
		Level:     level,
		Payload:   string(eventPayloadBytes),
		CreatedAt: now,
	})

	if to.IsTerminal() {
		finPayload, err := json.Marshal(map[string]any{
			"run_id":            runID,
			"final_status":      string(to),
			"best_parity_score": run.BestParityScore,
			"total_iterations":  iterNum,
			"ts":                now.Format(time.RFC3339Nano),
		})
		if err != nil {
			return nil, fmt.Errorf("marshal run.finished payload: %w", err)
		}
		finSeq, err := m.store.AppendEvent(ctx, store.RunEvent{
			RunID:           runID,
			IterationNumber: iterNum,
			EventType:       "run.finished",
			Level:           level,
			PayloadJSON:     string(finPayload),
			CreatedAt:       now,
		})
		if err != nil {
			return nil, err
		}
		m.bus.Publish(Event{
			Seq:       finSeq,
			RunID:     runID,
			Iteration: iterNum,
			Type:      "run.finished",
			Level:     level,
			Payload:   string(finPayload),
			CreatedAt: now,
		})
	}

	return &TransitionResult{
		RunID:        runID,
		From:         from,
		To:           to,
		TransitionID: rec.TransitionID,
		EventSeq:     rec.EventSeq,
		Timestamp:    now,
	}, nil
}

// EvaluateIteration applies the deterministic parity & regression rules in EVALUATING
// (docs/02-flows-and-diagrams.md Sections 1.1 and 4.2) and transitions to the next state.
func (m *Machine) EvaluateIteration(ctx context.Context, runID string, eval EvaluationInput) (State, error) {
	run, err := m.store.GetRun(ctx, runID)
	if err != nil {
		return "", err
	}
	if State(run.Status) != StateEVALUATING {
		return "", fmt.Errorf("%w: EvaluateIteration requires state %s, got %s", ErrInvalidTransition, StateEVALUATING, run.Status)
	}

	now := time.Now().UTC()
	minScore := m.cfg.EffectiveMinParityScore()
	failOnBlocking := m.cfg.ShouldFailOnBlockingMismatch()
	passed := eval.ParityScore >= minScore && (!failOnBlocking || eval.BlockingMismatches == 0)

	// Update current score/iteration first.
	progress := store.RunProgressUpdate{
		RunID:              runID,
		CurrentIteration:   &eval.IterationNumber,
		CurrentParityScore: &eval.ParityScore,
		UpdatedAt:          now,
	}
	if eval.CommitSHA != "" {
		progress.TargetCurrentSHA = &eval.CommitSHA
	}

	isRegression := eval.IterationNumber > 1 && eval.ParityScore < run.BestParityScore
	if !isRegression && (eval.IterationNumber == 1 || eval.ParityScore >= run.BestParityScore) {
		progress.BestParityScore = &eval.ParityScore
		if eval.CommitSHA != "" {
			progress.TargetBestSHA = &eval.CommitSHA
		}
	}

	if err := m.store.UpdateRunProgress(ctx, progress); err != nil {
		return "", err
	}

	meta := map[string]any{
		"iteration":           eval.IterationNumber,
		"parity_score":        eval.ParityScore,
		"best_parity_score":   maxFloat(run.BestParityScore, eval.ParityScore),
		"blocking_mismatches": eval.BlockingMismatches,
	}

	var next State
	var reason, errCode, errMsg string

	switch {
	case passed:
		next = StateVERIFIED
		reason = "parity_threshold_satisfied"
	case isRegression:
		next = StateROLLINGBACK
		reason = fmt.Sprintf("parity_regression: current %.2f < best %.2f", eval.ParityScore, run.BestParityScore)
	case eval.HealingAttemptsUsed < run.MaxHealingAttempts:
		next = StateHEALINGPREPARE
		reason = "parity_mismatch_healing_available"
	default:
		next = StateFAILED
		reason = "max_healing_attempts_exhausted"
		errCode = "PARITY_THRESHOLD_NOT_MET"
		errMsg = fmt.Sprintf("parity score %.2f below minimum %.2f with %d blocking mismatches", eval.ParityScore, minScore, eval.BlockingMismatches)
	}

	if _, err := m.Transition(ctx, runID, next, TransitionOptions{
		Reason:       reason,
		Iteration:    eval.IterationNumber,
		ErrorCode:    errCode,
		ErrorMessage: errMsg,
		Metadata:     meta,
	}); err != nil {
		return "", err
	}
	return next, nil
}

// Cancel transitions any non-terminal run into CANCELLED.
func (m *Machine) Cancel(ctx context.Context, runID, reason string) (*TransitionResult, error) {
	if reason == "" {
		reason = "cancelled_by_user"
	}
	return m.Transition(ctx, runID, StateCANCELLED, TransitionOptions{
		Reason: reason,
		Level:  "warn",
	})
}

// History returns the ordered transition log for runID.
func (m *Machine) History(ctx context.Context, runID string) ([]store.StateTransition, error) {
	return m.store.ListTransitions(ctx, runID)
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
