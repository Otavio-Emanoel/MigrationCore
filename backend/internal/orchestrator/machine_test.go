package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
)

func setupTestMachine(t *testing.T, yamlOverride string) (*Machine, *store.Store) {
	t.Helper()
	ctx := context.Background()

	yamlSrc := `
schema_version: "1.0"
project:
  name: "orders-service-migration"
legacy:
  repo_path: "./examples/orders-legacy"
  language: "java"
target:
  repo_path: "./examples/orders-target"
  language: "go"
ai:
  provider: "claude-code"
  max_healing_attempts: 2
`
	if yamlOverride != "" {
		yamlSrc = yamlOverride
	}

	cfg, cfgHash, err := config.Parse([]byte(yamlSrc))
	if err != nil {
		t.Fatalf("config.Parse failed: %v", err)
	}

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	redactor, err := security.NewRedactor(security.WithEnvSecrets([]string{"db_secret_token_999"}))
	if err != nil {
		t.Fatalf("NewRedactor failed: %v", err)
	}

	m := NewMachine(st, cfg, redactor, NewEventBus())
	_ = cfgHash
	return m, st
}

func newRunInput() CreateRunInput {
	return CreateRunInput{
		ConfigSnapshotYAML: "schema_version: \"1.0\"\n",
		ConfigHash:         "sha256:test",
		WorktreePath:       ".migrationcore/worktrees/test",
		LegacyCommitSHA:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TargetBaseSHA:      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
}

func TestExhaustiveStateTransitionMatrix(t *testing.T) {
	t.Parallel()

	expected := map[State]map[State]bool{
		StateIDLE:           {StatePREFLIGHT: true, StateCANCELLED: true},
		StatePREFLIGHT:      {StateDISCOVERING: true, StateFAILED: true, StateCANCELLED: true},
		StateDISCOVERING:    {StatePROVISIONING: true, StateFAILED: true, StateCANCELLED: true},
		StatePROVISIONING:   {StateVALIDATING: true, StateHEALINGPREPARE: true, StateFAILED: true, StateCANCELLED: true},
		StateVALIDATING:     {StateEVALUATING: true, StateFAILED: true, StateCANCELLED: true},
		StateEVALUATING:     {StateVERIFIED: true, StateROLLINGBACK: true, StateHEALINGPREPARE: true, StateFAILED: true, StateCANCELLED: true},
		StateHEALINGPREPARE: {StateHEALINGRUNNING: true, StateFAILED: true, StateCANCELLED: true},
		StateHEALINGRUNNING: {StatePROVISIONING: true, StateROLLINGBACK: true, StateCANCELLED: true},
		StateROLLINGBACK:    {StateHEALINGPREPARE: true, StateFAILED: true, StateCANCELLED: true},
		StateVERIFIED:       {},
		StateFAILED:         {},
		StateCANCELLED:      {},
	}

	states := ValidStates()
	if len(states) != 12 {
		t.Fatalf("expected 12 states, got %d", len(states))
	}

	for _, from := range states {
		for _, to := range states {
			want := expected[from][to]
			got := CanTransition(from, to)
			if got != want {
				t.Errorf("CanTransition(%s, %s) = %v; want %v", from, to, got, want)
			}
		}
	}
}

func TestMachineHappyPathAndTerminalGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := setupTestMachine(t, "")

	run, err := m.CreateRun(ctx, newRunInput())
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	// Subscribe before transitions to verify real-time event streaming.
	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	eventsCh, unsub := m.Bus().Subscribe(subCtx, run.ID)
	defer unsub()

	steps := []State{
		StatePREFLIGHT,
		StateDISCOVERING,
		StatePROVISIONING,
		StateVALIDATING,
		StateEVALUATING,
	}
	for _, next := range steps {
		if _, err := m.Transition(ctx, run.ID, next, TransitionOptions{Reason: "step_" + string(next)}); err != nil {
			t.Fatalf("Transition to %s failed: %v", next, err)
		}
	}

	next, err := m.EvaluateIteration(ctx, run.ID, EvaluationInput{
		IterationNumber:    1,
		CommitSHA:          "cccccccccccccccccccccccccccccccccccccccc",
		ParityScore:        99.4,
		BlockingMismatches: 0,
	})
	if err != nil {
		t.Fatalf("EvaluateIteration failed: %v", err)
	}
	if next != StateVERIFIED {
		t.Fatalf("got next state %s; want VERIFIED", next)
	}

	// Attempt to leave terminal VERIFIED state must fail with ErrTerminalState.
	_, err = m.Transition(ctx, run.ID, StatePREFLIGHT, TransitionOptions{Reason: "illegal"})
	if !errors.Is(err, ErrTerminalState) || !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrTerminalState + ErrInvalidTransition, got %v", err)
	}

	updatedRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedRun.Status != string(StateVERIFIED) || updatedRun.BestParityScore != 99.4 || updatedRun.FinishedAt == nil {
		t.Errorf("unexpected final run record: %+v", updatedRun)
	}

	history, err := m.History(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 6 {
		t.Errorf("expected 6 transitions in history, got %d", len(history))
	}

	// Verify subscriber received state changes and run.finished.
	var receivedTypes []string
	timeout := time.NewTimer(500 * time.Millisecond)
	defer timeout.Stop()
	for len(receivedTypes) < 7 {
		select {
		case ev := <-eventsCh:
			receivedTypes = append(receivedTypes, ev.Type)
		case <-timeout.C:
			t.Fatalf("timed out waiting for events, received %v", receivedTypes)
		}
	}
	if receivedTypes[len(receivedTypes)-1] != "run.finished" {
		t.Errorf("expected last event run.finished, got %q", receivedTypes[len(receivedTypes)-1])
	}
}

func TestMachineSelfHealingRegressionRollbackAndRetryExhaustion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := setupTestMachine(t, "")

	run, err := m.CreateRun(ctx, newRunInput())
	if err != nil {
		t.Fatal(err)
	}

	// Reach EVALUATING for iteration 1 with score 75.0 (below 98.0 -> HEALING_PREPARE).
	for _, s := range []State{StatePREFLIGHT, StateDISCOVERING, StatePROVISIONING, StateVALIDATING, StateEVALUATING} {
		if _, err := m.Transition(ctx, run.ID, s, TransitionOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	next, err := m.EvaluateIteration(ctx, run.ID, EvaluationInput{
		IterationNumber:     1,
		CommitSHA:           "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		ParityScore:         75.0,
		BlockingMismatches:  2,
		HealingAttemptsUsed: 0,
	})
	if err != nil || next != StateHEALINGPREPARE {
		t.Fatalf("iter 1 evaluate = (%s, %v); want HEALING_PREPARE", next, err)
	}

	// Apply healing attempt 1 and re-validate -> score regresses to 60.0 -> ROLLING_BACK.
	for _, s := range []State{StateHEALINGRUNNING, StatePROVISIONING, StateVALIDATING, StateEVALUATING} {
		if _, err := m.Transition(ctx, run.ID, s, TransitionOptions{Iteration: 2}); err != nil {
			t.Fatal(err)
		}
	}

	next, err = m.EvaluateIteration(ctx, run.ID, EvaluationInput{
		IterationNumber:     2,
		CommitSHA:           "dddddddddddddddddddddddddddddddddddddddd",
		ParityScore:         60.0,
		BlockingMismatches:  3,
		HealingAttemptsUsed: 1,
	})
	if err != nil || next != StateROLLINGBACK {
		t.Fatalf("iter 2 regression evaluate = (%s, %v); want ROLLING_BACK", next, err)
	}

	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.BestParityScore != 75.0 || gotRun.TargetBestSHA != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("regression overwrote best checkpoint: bestScore=%v bestSHA=%s", gotRun.BestParityScore, gotRun.TargetBestSHA)
	}

	// Rollback -> HEALING_PREPARE -> attempt 2 -> EVALUATING -> still failing -> FAILED (attempts exhausted).
	for _, s := range []State{StateHEALINGPREPARE, StateHEALINGRUNNING, StatePROVISIONING, StateVALIDATING, StateEVALUATING} {
		if _, err := m.Transition(ctx, run.ID, s, TransitionOptions{Iteration: 3}); err != nil {
			t.Fatal(err)
		}
	}

	next, err = m.EvaluateIteration(ctx, run.ID, EvaluationInput{
		IterationNumber:     3,
		CommitSHA:           "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		ParityScore:         82.0,
		BlockingMismatches:  1,
		HealingAttemptsUsed: 2,
	})
	if err != nil || next != StateFAILED {
		t.Fatalf("iter 3 exhausted evaluate = (%s, %v); want FAILED", next, err)
	}
}

func TestMachineRejectsInvalidTransitionActiveConflictAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := setupTestMachine(t, "")

	run, err := m.CreateRun(ctx, newRunInput())
	if err != nil {
		t.Fatal(err)
	}

	// Creating a second run while first is active must fail with ErrActiveRunConflict.
	if _, err := m.CreateRun(ctx, newRunInput()); !errors.Is(err, ErrActiveRunConflict) {
		t.Fatalf("expected ErrActiveRunConflict, got %v", err)
	}

	// Direct jump IDLE -> VALIDATING must fail.
	if _, err := m.Transition(ctx, run.ID, StateVALIDATING, TransitionOptions{}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition for IDLE -> VALIDATING, got %v", err)
	}

	// Secret inside TransitionOptions must be redacted before SQLite persistence.
	if _, err := m.Transition(ctx, run.ID, StatePREFLIGHT, TransitionOptions{
		Reason: "auth failed with AKIAIOSFODNN7EXAMPLE and db_secret_token_999",
		Metadata: map[string]any{
			"dsn": "postgres://user:my_pass@localhost:5432/db",
		},
	}); err != nil {
		t.Fatal(err)
	}

	history, err := st.ListTransitions(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("expected 1 transition, got %d", len(history))
	}
	if history[0].Reason != "auth failed with [REDACTED:AWS_KEY] and [REDACTED:ENV_SECRET]" {
		t.Errorf("unexpected unredacted reason: %q", history[0].Reason)
	}
	if history[0].MetadataJSON != `{"dsn":"postgres://[REDACTED:DSN_CREDENTIALS]@localhost:5432/db"}` {
		t.Errorf("unexpected unredacted metadata: %s", history[0].MetadataJSON)
	}

	// Cancel from PREFLIGHT must succeed.
	if _, err := m.Cancel(ctx, run.ID, "user aborted"); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
}

func TestMachineConcurrentTransitionAndCancelSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := setupTestMachine(t, "")

	run, err := m.CreateRun(ctx, newRunInput())
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = m.Transition(ctx, run.ID, StatePREFLIGHT, TransitionOptions{Reason: "start"})
	}()
	go func() {
		defer wg.Done()
		_, _ = m.Cancel(ctx, run.ID, "race_cancel")
	}()
	wg.Wait()
}
