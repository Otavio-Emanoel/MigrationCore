CREATE TABLE IF NOT EXISTS schema_migrations (
    version     INTEGER PRIMARY KEY,
    applied_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
    id                   TEXT PRIMARY KEY,
    project_name         TEXT NOT NULL,
    status               TEXT NOT NULL CHECK (status IN (
        'IDLE', 'PREFLIGHT', 'DISCOVERING', 'PROVISIONING', 'VALIDATING',
        'EVALUATING', 'VERIFIED', 'HEALING_PREPARE', 'HEALING_RUNNING',
        'ROLLING_BACK', 'FAILED', 'CANCELLED'
    )),
    config_hash          TEXT NOT NULL,
    config_snapshot_yaml TEXT NOT NULL,
    legacy_path          TEXT NOT NULL,
    target_path          TEXT NOT NULL,
    worktree_path        TEXT NOT NULL,
    legacy_commit_sha    TEXT NOT NULL,
    target_base_sha      TEXT NOT NULL,
    target_best_sha      TEXT NOT NULL,
    target_current_sha   TEXT NOT NULL,
    best_parity_score    REAL NOT NULL DEFAULT 0.0,
    current_parity_score REAL NOT NULL DEFAULT 0.0,
    current_iteration    INTEGER NOT NULL DEFAULT 0,
    max_healing_attempts INTEGER NOT NULL DEFAULT 3,
    test_plan_path       TEXT,
    error_code           TEXT,
    error_message        TEXT,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL,
    finished_at          TEXT
);

CREATE INDEX IF NOT EXISTS idx_runs_status_created
    ON runs (status, created_at DESC);

CREATE TABLE IF NOT EXISTS run_state_transitions (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id        TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    from_state    TEXT NOT NULL,
    to_state      TEXT NOT NULL,
    reason        TEXT NOT NULL,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_transitions_run_id
    ON run_state_transitions (run_id, id ASC);

CREATE TABLE IF NOT EXISTS iterations (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id                TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    iteration_number      INTEGER NOT NULL,
    commit_sha            TEXT NOT NULL,
    status                TEXT NOT NULL CHECK (status IN ('PASSED', 'FAILED', 'INFRA_ERROR', 'COMPILE_ERROR')),
    parity_score          REAL NOT NULL DEFAULT 0.0,
    total_cases           INTEGER NOT NULL DEFAULT 0,
    passed_cases          INTEGER NOT NULL DEFAULT 0,
    failed_cases          INTEGER NOT NULL DEFAULT 0,
    blocking_mismatches   INTEGER NOT NULL DEFAULT 0,
    dimension_scores_json TEXT NOT NULL DEFAULT '{}',
    report_path           TEXT NOT NULL,
    duration_ms           INTEGER NOT NULL DEFAULT 0,
    created_at            TEXT NOT NULL,
    UNIQUE (run_id, iteration_number)
);

CREATE INDEX IF NOT EXISTS idx_iterations_run_num
    ON iterations (run_id, iteration_number DESC);

CREATE TABLE IF NOT EXISTS test_case_results (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    iteration_id      INTEGER NOT NULL REFERENCES iterations(id) ON DELETE CASCADE,
    run_id            TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    case_id           TEXT NOT NULL,
    case_name         TEXT NOT NULL,
    method            TEXT NOT NULL,
    path              TEXT NOT NULL,
    passed            INTEGER NOT NULL CHECK (passed IN (0, 1)),
    blocking          INTEGER NOT NULL CHECK (blocking IN (0, 1)),
    case_score        REAL NOT NULL,
    legacy_status     INTEGER,
    target_status     INTEGER,
    legacy_latency_ms REAL,
    target_latency_ms REAL,
    diff_summary_json TEXT NOT NULL DEFAULT '{}',
    created_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_case_results_iter
    ON test_case_results (iteration_id, passed, blocking DESC);

CREATE TABLE IF NOT EXISTS healing_attempts (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id               TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    iteration_number     INTEGER NOT NULL,
    attempt_number       INTEGER NOT NULL,
    provider             TEXT NOT NULL,
    model                TEXT NOT NULL,
    base_commit_sha      TEXT NOT NULL,
    resulting_commit_sha TEXT,
    status               TEXT NOT NULL CHECK (status IN (
        'PREPARING', 'RUNNING', 'APPLIED', 'ROLLED_BACK', 'POLICY_VIOLATION', 'TIMED_OUT', 'FAILED'
    )),
    rollback_reason      TEXT,
    diagnostic_path      TEXT NOT NULL,
    patch_diff_path      TEXT,
    files_modified_json  TEXT NOT NULL DEFAULT '[]',
    lines_added          INTEGER NOT NULL DEFAULT 0,
    lines_removed        INTEGER NOT NULL DEFAULT 0,
    duration_ms          INTEGER NOT NULL DEFAULT 0,
    cli_exit_code        INTEGER,
    created_at           TEXT NOT NULL,
    finished_at          TEXT,
    UNIQUE (run_id, attempt_number)
);

CREATE INDEX IF NOT EXISTS idx_healing_run_attempt
    ON healing_attempts (run_id, attempt_number ASC);

CREATE TABLE IF NOT EXISTS run_events (
    seq              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id           TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    iteration_number INTEGER NOT NULL DEFAULT 0,
    event_type       TEXT NOT NULL,
    level            TEXT NOT NULL CHECK (level IN ('debug', 'info', 'warn', 'error')),
    payload_json     TEXT NOT NULL,
    created_at       TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_run_events_replay
    ON run_events (run_id, seq ASC);
