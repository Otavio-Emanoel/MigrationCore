export type RunState =
  | "IDLE"
  | "PREFLIGHT"
  | "DISCOVERING"
  | "PROVISIONING"
  | "VALIDATING"
  | "EVALUATING"
  | "HEALING_PREPARE"
  | "HEALING_RUNNING"
  | "ROLLING_BACK"
  | "VERIFIED"
  | "FAILED"
  | "CANCELLED";

export const ALL_RUN_STATES: readonly RunState[] = [
  "IDLE",
  "PREFLIGHT",
  "DISCOVERING",
  "PROVISIONING",
  "VALIDATING",
  "EVALUATING",
  "HEALING_PREPARE",
  "HEALING_RUNNING",
  "ROLLING_BACK",
  "VERIFIED",
  "FAILED",
  "CANCELLED",
] as const;

export const TERMINAL_STATES: ReadonlySet<RunState> = new Set<RunState>([
  "VERIFIED",
  "FAILED",
  "CANCELLED",
]);

export type HealingStatus =
  | "RUNNING"
  | "APPLIED"
  | "ROLLED_BACK"
  | "POLICY_VIOLATION"
  | "TIMED_OUT"
  | "FAILED";

export interface ProblemDetails {
  type: string;
  title: string;
  status: number;
  detail: string;
  instance: string;
  error_code: string;
}

export interface HealthResponse {
  status: string;
  version: string;
  sqlite: string;
  uptime_seconds: number;
}

export interface PreflightCheck {
  name: string;
  ok: boolean;
  version?: string;
  provider?: string;
  detail: string;
}

export interface PreflightReport {
  ready: boolean;
  checked_at: string;
  checks: PreflightCheck[];
}

export interface ParsedConfigSummary {
  project_name: string;
  project_description: string;
  legacy_repo_path: string;
  legacy_language: string;
  legacy_framework: string;
  target_repo_path: string;
  target_language: string;
  target_framework: string;
  ai_provider: string;
  ai_model: string;
  min_parity_score: number;
  max_healing_attempts: number;
  server_host: string;
  server_port: number;
}

export interface ConfigResponse {
  config_hash: string;
  raw_yaml: string;
  parsed: ParsedConfigSummary;
}

export interface RunCreatedResponse {
  id: string;
  project_name: string;
  status: RunState;
  current_iteration: number;
  best_parity_score: number;
  max_healing_attempts: number;
  created_at: string;
}

export interface RunListItem {
  id: string;
  project_name: string;
  status: RunState;
  current_iteration: number;
  best_parity_score: number;
  current_parity_score: number;
  max_healing_attempts: number;
  healing_attempts_count: number;
  error_code: string | null;
  created_at: string;
  finished_at: string | null;
}

export interface RunListResponse {
  items: RunListItem[];
  total: number;
  limit: number;
  offset: number;
}

export interface StateTransition {
  from_state: RunState;
  to_state: RunState;
  reason: string;
  created_at: string;
}

export interface IterationSummary {
  iteration_number: number;
  commit_sha: string;
  status: string;
  parity_score: number;
  total_cases: number;
  passed_cases: number;
  failed_cases: number;
  blocking_mismatches: number;
  duration_ms: number;
  created_at: string;
}

export interface RunDetail {
  id: string;
  project_name: string;
  status: RunState;
  legacy_path: string;
  target_path: string;
  worktree_path: string;
  worktree_available: boolean;
  test_plan_available: boolean;
  legacy_commit_sha: string;
  target_base_sha: string;
  target_best_sha: string;
  target_current_sha: string;
  best_parity_score: number;
  current_parity_score: number;
  current_iteration: number;
  max_healing_attempts: number;
  healing_attempts_count: number;
  error_code: string | null;
  error_message: string | null;
  created_at: string;
  updated_at: string;
  finished_at: string | null;
  transitions: StateTransition[];
  iterations: IterationSummary[];
}

export interface CancelRunResponse {
  id: string;
  status: RunState;
  message: string;
}

export interface HTTPRoute {
  method: string;
  path: string;
  source_origin: string;
  request_schema?: Record<string, unknown>;
  response_statuses?: number[];
}

export interface TestCase {
  id: string;
  name: string;
  blocking: boolean;
  weight: number;
  reset_state_before: boolean;
  request: {
    method: string;
    path: string;
    headers: Record<string, string>;
    query: Record<string, string>;
    body: unknown;
  };
  side_effect_probes: {
    postgres_tables: string[];
    sqs_queues: string[];
    s3_buckets: string[];
    dynamodb_tables: string[];
  };
  normalization_overrides?: {
    ignore_json_paths?: string[];
  };
}

export interface TestPlan {
  schema_version: string;
  run_id: string;
  generated_at: string;
  source_contracts: {
    http_routes: HTTPRoute[];
    postgres_tables: string[];
    aws_resources: {
      sqs_queues: string[];
      s3_buckets: string[];
      dynamodb_tables: string[];
    };
    env_vars: string[];
  };
  seed: {
    sql_files: string[];
    reset_between_cases: boolean;
  };
  cases: TestCase[];
  load_scenarios: Array<{
    id: string;
    method: string;
    path: string;
    duration_seconds: number;
    concurrency: number;
  }>;
}

export type DimensionKey =
  | "http"
  | "postgres"
  | "sqs"
  | "s3"
  | "dynamodb"
  | "latency";

export interface DimensionScore {
  active: boolean;
  configured_weight: number;
  effective_weight: number;
  raw_score: number;
  weighted_contribution: number;
  checks_passed: number;
  checks_total: number;
}

export interface JSONDiff {
  path: string;
  kind: string;
  legacy_value: unknown;
  target_value: unknown;
}

export interface HeaderDiff {
  header: string;
  legacy_value: string;
  target_value: string;
}

export interface HTTPDiffResult {
  matched: boolean;
  legacy_status: number;
  target_status: number;
  legacy_latency_ms: number;
  target_latency_ms: number;
  legacy_body: unknown;
  target_body: unknown;
  json_diffs: JSONDiff[];
  header_diffs: HeaderDiff[];
  normalized_fields: string[];
}

export interface PostgresTableDiff {
  table: string;
  legacy_delta_rows: number;
  target_delta_rows: number;
  row_mismatches: Array<Record<string, unknown>>;
}

export interface SQSQueueDiff {
  queue: string;
  legacy_messages_count: number;
  target_messages_count: number;
  dlq_name?: string;
  target_dlq_count: number;
  reason?: string;
}

export interface S3BucketDiff {
  bucket: string;
  legacy_objects: number;
  target_objects: number;
  content_type_matched: boolean;
  size_bytes_delta: number;
  sha256_matched: boolean;
}

export interface DynamoDBTableDiff {
  table: string;
  legacy_items_delta: number;
  target_items_delta: number;
  item_mismatches: Array<Record<string, unknown>>;
}

export interface SideEffectsResult {
  postgres: {
    matched: boolean;
    table_diffs: PostgresTableDiff[];
  };
  sqs: {
    matched: boolean;
    queue_diffs: SQSQueueDiff[];
  };
  s3: {
    matched: boolean;
    bucket_diffs: S3BucketDiff[];
  };
  dynamodb: {
    matched: boolean;
    table_diffs: DynamoDBTableDiff[];
  };
}

export interface CaseParityResult {
  case_id: string;
  case_name: string;
  passed: boolean;
  blocking: boolean;
  case_score: number;
  http: HTTPDiffResult;
  side_effects: SideEffectsResult;
}

export interface ParityReport {
  schema_version: string;
  run_id: string;
  iteration: number;
  commit_sha: string;
  status: string;
  summary: {
    parity_score: number;
    passed: boolean;
    total_cases: number;
    passed_cases: number;
    failed_cases: number;
    blocking_mismatches: number;
    duration_ms: number;
  };
  dimensions: Record<DimensionKey, DimensionScore>;
  cases: CaseParityResult[];
  load_metrics: {
    enabled: boolean;
    passed: boolean;
    legacy_p50_ms: number;
    target_p50_ms: number;
    legacy_p95_ms: number;
    target_p95_ms: number;
    legacy_p99_ms: number;
    target_p99_ms: number;
    legacy_error_rate_pct: number;
    target_error_rate_pct: number;
  };
  infra_diagnostics: {
    tflocal_applied: boolean;
    tflocal_resources_count: number;
    legacy_logs_tail: string[];
    target_logs_tail: string[];
  };
}

export interface HealingAttemptDetail {
  attempt_number: number;
  iteration_number: number;
  provider: string;
  model: string;
  base_commit_sha: string;
  resulting_commit_sha: string | null;
  status: HealingStatus;
  rollback_reason: string | null;
  files_modified: string[];
  lines_added: number;
  lines_removed: number;
  duration_ms: number;
  cli_exit_code: number | null;
  created_at: string;
  finished_at: string | null;
  patch_diff: string;
  diagnostic?: Record<string, unknown> | null;
}

export interface HealingTimelineResponse {
  run_id: string;
  run_status: RunState;
  target_base_sha: string;
  target_best_sha: string;
  worktree_path: string;
  worktree_available: boolean;
  attempts: HealingAttemptDetail[];
}

export interface ExportBranchResponse {
  mode: "create_branch";
  branch_name: string;
  base_commit_sha: string;
  exported_commit_sha: string;
  files_changed: number;
}

export interface WorktreeDeleteResponse {
  run_id: string;
  removed: boolean;
  worktree_path: string;
  message: string;
}

export type SSEEventType =
  | "run.created"
  | "run.state_changed"
  | "stage.progress"
  | "log.line"
  | "case.completed"
  | "iteration.scored"
  | "healing.started"
  | "healing.output"
  | "healing.completed"
  | "run.finished";

export interface SSEEvent {
  seq: number;
  type: SSEEventType;
  run_id: string;
  iteration: number;
  ts: string;
  data: Record<string, unknown>;
}
