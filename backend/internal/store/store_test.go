package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openMemoryStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) failed: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close store failed: %v", err)
		}
	})
	return st
}

func makeSampleRun(id string) Run {
	now := time.Now().UTC().Truncate(time.Millisecond)
	return Run{
		ID:                 id,
		ProjectName:        "orders-service-migration",
		Status:             "IDLE",
		ConfigHash:         "sha256:abc123",
		ConfigSnapshotYAML: "schema_version: \"1.0\"\n",
		LegacyPath:         "./examples/orders-legacy",
		TargetPath:         "./examples/orders-target",
		WorktreePath:       ".migrationcore/worktrees/" + id,
		LegacyCommitSHA:    "1111111111111111111111111111111111111111",
		TargetBaseSHA:      "2222222222222222222222222222222222222222",
		TargetBestSHA:      "2222222222222222222222222222222222222222",
		TargetCurrentSHA:   "2222222222222222222222222222222222222222",
		MaxHealingAttempts: 3,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
}

func TestOpenFileBackedWALAndIdempotentMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "state.db")

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}

	jm, err := st.QueryPragma(ctx, "journal_mode")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(jm, "wal") {
		t.Errorf("journal_mode = %q; want wal", jm)
	}

	fk, err := st.QueryPragma(ctx, "foreign_keys")
	if err != nil {
		t.Fatal(err)
	}
	if fk != "1" {
		t.Errorf("foreign_keys = %q; want 1", fk)
	}

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-open must be idempotent without re-running migration 1.
	st2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	defer st2.Close()
}

func TestRunsCRUDActiveCheckAndCascadeDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMemoryStore(t)

	run1 := makeSampleRun("run-001")
	if err := st.CreateRun(ctx, run1); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	active, activeID, err := st.HasActiveRun(ctx, run1.ProjectName)
	if err != nil {
		t.Fatal(err)
	}
	if !active || activeID != "run-001" {
		t.Fatalf("HasActiveRun = (%v, %q); want (true, run-001)", active, activeID)
	}

	got, err := st.GetRun(ctx, "run-001")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "IDLE" || got.ProjectName != run1.ProjectName {
		t.Errorf("unexpected fetched run: %+v", got)
	}

	// Transition IDLE -> PREFLIGHT -> VERIFIED
	if _, err := st.RecordStateTransition(ctx, RecordTransitionInput{
		RunID:        "run-001",
		FromState:    "IDLE",
		ToState:      "PREFLIGHT",
		Reason:       "started",
		EventPayload: `{"from_state":"IDLE","to_state":"PREFLIGHT"}`,
		Timestamp:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordStateTransition IDLE->PREFLIGHT failed: %v", err)
	}

	if _, err := st.RecordStateTransition(ctx, RecordTransitionInput{
		RunID:        "run-001",
		FromState:    "PREFLIGHT",
		ToState:      "VERIFIED",
		Reason:       "completed",
		Terminal:     true,
		EventPayload: `{"from_state":"PREFLIGHT","to_state":"VERIFIED"}`,
		Timestamp:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordStateTransition PREFLIGHT->VERIFIED failed: %v", err)
	}

	active, _, err = st.HasActiveRun(ctx, run1.ProjectName)
	if err != nil {
		t.Fatal(err)
	}
	if active {
		t.Error("expected no active run after reaching VERIFIED")
	}

	runs, total, err := st.ListRuns(ctx, ListRunsFilter{Status: "VERIFIED"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(runs) != 1 || runs[0].FinishedAt == nil {
		t.Fatalf("unexpected ListRuns result: total=%d runs=%+v", total, runs)
	}

	transitions, err := st.ListTransitions(ctx, "run-001")
	if err != nil {
		t.Fatal(err)
	}
	if len(transitions) != 2 {
		t.Fatalf("got %d transitions; want 2", len(transitions))
	}

	// Delete run and verify cascading cleanup.
	if err := st.DeleteRun(ctx, "run-001"); err != nil {
		t.Fatalf("DeleteRun failed: %v", err)
	}
	if _, err := st.GetRun(ctx, "run-001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound after delete, got %v", err)
	}
	afterDelTransitions, err := st.ListTransitions(ctx, "run-001")
	if err != nil {
		t.Fatal(err)
	}
	if len(afterDelTransitions) != 0 {
		t.Errorf("expected cascade delete of transitions, found %d", len(afterDelTransitions))
	}
}

func TestIterationsCasesHealingAndEventReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMemoryStore(t)

	run := makeSampleRun("run-002")
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	legacyStatus := 201
	targetStatus := 201
	legacyLat := 18.4
	targetLat := 11.2

	iterID, err := st.CreateIterationWithCases(ctx, Iteration{
		RunID:               "run-002",
		IterationNumber:     1,
		CommitSHA:           run.TargetBaseSHA,
		Status:              "FAILED",
		ParityScore:         68.42,
		TotalCases:          2,
		PassedCases:         1,
		FailedCases:         1,
		BlockingMismatches:  2,
		DimensionScoresJSON: `{"http":{"raw_score":50.0}}`,
		ReportPath:          ".migrationcore/runs/run-002/parity-report-iter-1.json",
		DurationMS:          28410,
		CreatedAt:           now,
	}, []TestCaseResult{
		{
			CaseID:          "TC-002",
			CaseName:        "empty items",
			Method:          "POST",
			Path:            "/v1/orders",
			Passed:          true,
			Blocking:        true,
			CaseScore:       100.0,
			LegacyStatus:    &legacyStatus,
			TargetStatus:    &targetStatus,
			LegacyLatencyMS: &legacyLat,
			TargetLatencyMS: &targetLat,
			DiffSummaryJSON: `{}`,
			CreatedAt:       now,
		},
		{
			CaseID:          "TC-001",
			CaseName:        "create order",
			Method:          "POST",
			Path:            "/v1/orders",
			Passed:          false,
			Blocking:        true,
			CaseScore:       68.42,
			LegacyStatus:    &legacyStatus,
			TargetStatus:    &targetStatus,
			DiffSummaryJSON: `{"status":"mismatch"}`,
			CreatedAt:       now,
		},
	})
	if err != nil {
		t.Fatalf("CreateIterationWithCases failed: %v", err)
	}

	gotIter, err := st.GetIteration(ctx, "run-002", 1)
	if err != nil {
		t.Fatal(err)
	}
	if gotIter.ID != iterID || gotIter.ParityScore != 68.42 {
		t.Errorf("unexpected iteration: %+v", gotIter)
	}

	cases, err := st.ListCaseResults(ctx, iterID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || cases[0].CaseID != "TC-001" {
		t.Errorf("expected failed blocking case TC-001 first, got %+v", cases)
	}

	// Healing attempt CRUD
	_, err = st.CreateHealingAttempt(ctx, HealingAttempt{
		RunID:             "run-002",
		IterationNumber:   1,
		AttemptNumber:     1,
		Provider:          "claude-code",
		Model:             "sonnet",
		BaseCommitSHA:     run.TargetBaseSHA,
		Status:            "PREPARING",
		DiagnosticPath:    ".migrationcore/runs/run-002/diagnostic-attempt-1.json",
		FilesModifiedJSON: "[]",
		CreatedAt:         now,
	})
	if err != nil {
		t.Fatalf("CreateHealingAttempt failed: %v", err)
	}

	exitCode := 0
	fin := now.Add(12 * time.Second)
	if err := st.UpdateHealingAttempt(ctx, HealingAttempt{
		RunID:              "run-002",
		AttemptNumber:      1,
		Status:             "APPLIED",
		ResultingCommitSHA: "3333333333333333333333333333333333333333",
		PatchDiffPath:      ".migrationcore/runs/run-002/patch-1.diff",
		FilesModifiedJSON:  `["internal/orders/handler.go"]`,
		LinesAdded:         14,
		LinesRemoved:       4,
		DurationMS:         12000,
		CLIExitCode:        &exitCode,
		FinishedAt:         &fin,
	}); err != nil {
		t.Fatalf("UpdateHealingAttempt failed: %v", err)
	}

	attempts, err := st.ListHealingAttempts(ctx, "run-002")
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].Status != "APPLIED" || attempts[0].LinesAdded != 14 {
		t.Errorf("unexpected healing attempts: %+v", attempts)
	}

	// Event replay ordering via Last-Event-ID (seq)
	seq1, err := st.AppendEvent(ctx, RunEvent{RunID: "run-002", IterationNumber: 1, EventType: "stage.progress", Level: "info", PayloadJSON: `{"step":1}`, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	seq2, err := st.AppendEvent(ctx, RunEvent{RunID: "run-002", IterationNumber: 1, EventType: "iteration.scored", Level: "info", PayloadJSON: `{"step":2}`, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}

	replayed, err := st.ListEventsAfter(ctx, "run-002", seq1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed) != 1 || replayed[0].Seq != seq2 || replayed[0].EventType != "iteration.scored" {
		t.Errorf("unexpected SSE replay result: %+v", replayed)
	}
}

func TestStoreCheckConstraintsEnforced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMemoryStore(t)

	badRun := makeSampleRun("bad-run")
	badRun.Status = "INVALID_STATE"
	if err := st.CreateRun(ctx, badRun); err == nil {
		t.Fatal("expected CHECK constraint error for invalid run status")
	}

	goodRun := makeSampleRun("good-run")
	if err := st.CreateRun(ctx, goodRun); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, RunEvent{
		RunID:       "good-run",
		EventType:   "log.line",
		Level:       "fatal",
		PayloadJSON: "{}",
		CreatedAt:   time.Now().UTC(),
	}); err == nil {
		t.Fatal("expected CHECK constraint error for invalid run_events level")
	}
}

func TestRecoverInterruptedRunsAndPruneTerminalRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMemoryStore(t)

	baseTime := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Millisecond)
	mkRun := func(id, status string, offset time.Duration) Run {
		r := makeSampleRun(id)
		r.Status = status
		r.CreatedAt = baseTime.Add(offset)
		r.UpdatedAt = r.CreatedAt
		if status == "VERIFIED" || status == "FAILED" || status == "CANCELLED" {
			fin := r.CreatedAt.Add(10 * time.Second)
			r.FinishedAt = &fin
		}
		return r
	}

	// Create 1 active (VALIDATING) run and 3 terminal runs.
	for _, r := range []Run{
		mkRun("run-active", "VALIDATING", 4*time.Minute),
		mkRun("run-old-1", "VERIFIED", 1*time.Minute),
		mkRun("run-old-2", "FAILED", 2*time.Minute),
		mkRun("run-new-3", "CANCELLED", 3*time.Minute),
	} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	recovered, err := st.RecoverInterruptedRuns(ctx, "unclean shutdown")
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns failed: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("recovered = %d, want 1", recovered)
	}

	gotActive, err := st.GetRun(ctx, "run-active")
	if err != nil {
		t.Fatal(err)
	}
	if gotActive.Status != "FAILED" || gotActive.ErrorCode != "SERVER_RESTARTED" || gotActive.FinishedAt == nil {
		t.Fatalf("unexpected recovered run state: %+v", gotActive)
	}

	active, _, err := st.HasActiveRun(ctx, "orders-service-migration")
	if err != nil || active {
		t.Fatalf("expected HasActiveRun=false after recovery, got active=%v err=%v", active, err)
	}

	// Now all 4 runs are terminal. Keep max 2 -> should prune the 2 oldest (run-old-1, run-old-2).
	pruned, err := st.PruneTerminalRuns(ctx, 2)
	if err != nil {
		t.Fatalf("PruneTerminalRuns failed: %v", err)
	}
	if len(pruned) != 2 {
		t.Fatalf("pruned %d runs, want 2", len(pruned))
	}
	if pruned[0].ID != "run-old-2" && pruned[1].ID != "run-old-1" {
		t.Fatalf("unexpected pruned IDs: %+v", []string{pruned[0].ID, pruned[1].ID})
	}
	_, total, err := st.ListRuns(ctx, ListRunsFilter{Limit: 10})
	if err != nil || total != 2 {
		t.Fatalf("expected 2 remaining runs after prune, got total=%d err=%v", total, err)
	}
}
