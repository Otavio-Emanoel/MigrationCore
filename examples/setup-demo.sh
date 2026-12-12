#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEMO_DIR="${ROOT_DIR}/.demo-workspace"
CFG_OUT="${ROOT_DIR}/config.demo.yaml"

rm -rf "${DEMO_DIR}"
mkdir -p "${DEMO_DIR}"

cp -a "${ROOT_DIR}/examples/orders-legacy" "${DEMO_DIR}/orders-legacy"
cp -a "${ROOT_DIR}/examples/orders-target" "${DEMO_DIR}/orders-target"
cp -a "${ROOT_DIR}/examples/shared" "${DEMO_DIR}/shared"

init_git_repo() {
  local repo_dir="$1"
  local msg="$2"
  git -C "${repo_dir}" init -b main >/dev/null
  git -C "${repo_dir}" config user.name "MigrationCore Demo"
  git -C "${repo_dir}" config user.email "demo@migrationcore.local"
  git -C "${repo_dir}" add -A
  git -C "${repo_dir}" commit -m "${msg}" >/dev/null
}

init_git_repo "${DEMO_DIR}/orders-legacy" "chore: initial orders-legacy snapshot"
init_git_repo "${DEMO_DIR}/orders-target" "chore: initial orders-target migration baseline"

AI_PROVIDER="${MC_DEMO_AI_PROVIDER:-}"
AI_MODEL="${MC_DEMO_AI_MODEL:-}"

if [ -z "${AI_PROVIDER}" ]; then
  if command -v agy >/dev/null 2>&1; then
    AI_PROVIDER="antigravity"
    AI_MODEL="${AI_MODEL:-default}"
  elif command -v claude >/dev/null 2>&1; then
    AI_PROVIDER="claude-code"
    AI_MODEL="${AI_MODEL:-sonnet}"
  elif command -v gemini >/dev/null 2>&1; then
    AI_PROVIDER="gemini-cli"
    AI_MODEL="${AI_MODEL:-default}"
  elif command -v codex >/dev/null 2>&1; then
    AI_PROVIDER="codex"
    AI_MODEL="${AI_MODEL:-default}"
  else
    AI_PROVIDER="claude-code"
    AI_MODEL="${AI_MODEL:-sonnet}"
  fi
else
  AI_MODEL="${AI_MODEL:-default}"
fi

cat > "${CFG_OUT}" <<'YAML'
schema_version: "1.0"

project:
  name: "orders-service-demo"
  description: "Demo end-to-end MigrationCore (orders-legacy Node/Express -> orders-target Go + LocalStack)"

legacy:
  repo_path: "./.demo-workspace/orders-legacy"
  language: "typescript"
  framework: "express"
  build_mode: "dockerfile"
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  healthcheck:
    path: "/healthz"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 60
  env:
    NODE_ENV: "test"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "DATABASE_URL"
    migrations_dir: "./.demo-workspace/orders-legacy/db/migrations"

target:
  repo_path: "./.demo-workspace/orders-target"
  language: "go"
  framework: "net/http"
  build_mode: "dockerfile"
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  compile_gate_command: "go test ./..."
  healthcheck:
    path: "/healthz"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 60
  env:
    APP_ENV: "localstack"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "DATABASE_URL"
    migrations_dir: "./.demo-workspace/orders-target/migrations"
  terraform:
    enabled: true
    dir: "./.demo-workspace/orders-target/infra/terraform"
    var_files:
      - "localstack.tfvars"
    env_output_mapping:
      orders_queue_url: "SQS_ORDERS_QUEUE_URL"
      orders_dlq_url: "SQS_ORDERS_DLQ_URL"
      invoices_bucket_name: "S3_INVOICES_BUCKET"
      orders_audit_table: "DYNAMODB_AUDIT_TABLE"

discovery:
  strategy: "hybrid"
  openapi_path: "./.demo-workspace/orders-legacy/openapi.yaml"
  include_paths:
    - "src/**"
    - "internal/**"
    - "cmd/**"
  exclude_paths:
    - "**/vendor/**"
    - "**/node_modules/**"
    - "**/*_test.go"
  max_cases_per_endpoint: 5
  generate_negative_cases: true

infrastructure:
  docker_network_prefix: "mc"
  container_limits:
    memory_mb: 1024
    cpus: 1.5
    pids_limit: 256
  localstack:
    enabled: true
    image: "localstack/localstack:3.8"
    services:
      - "sqs"
      - "s3"
      - "dynamodb"
    region: "us-east-1"
    startup_timeout_seconds: 90

validation:
  parallel_workers: 4
  request_timeout_ms: 5000
  global_timeout_seconds: 300
  seed_sql:
    - "./.demo-workspace/shared/seed_orders.sql"
  reset_between_cases: true
  side_effect_settle_ms: 300
  load_profile:
    enabled: false

normalization:
  ignore_json_paths:
    - "$.id"
    - "$.order_id"
    - "$.created_at"
    - "$.updated_at"
  regex_scrubbers:
    - name: "uuid_v4_or_v7"
      pattern: "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
      replacement: "<UUID>"
    - name: "iso8601_timestamp"
      pattern: "\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d+)?(Z|[+-]\\d{2}:\\d{2})"
      replacement: "<TIMESTAMP>"
  float_epsilon: 0.001
  timestamp_tolerance_ms: 5000
  header_whitelist:
    - "Content-Type"
    - "X-Order-Version"

parity_score:
  min_score: 98.0
  fail_on_blocking_mismatch: true
  weights:
    http: 0.40
    postgres: 0.25
    sqs: 0.15
    s3: 0.10
    dynamodb: 0.05
    latency: 0.05

YAML

cat >> "${CFG_OUT}" <<YAML
ai:
  provider: "${AI_PROVIDER}"
  model: "${AI_MODEL}"
  timeout_seconds: 180
  max_healing_attempts: 3
  heal_infra_errors: true
YAML

cat >> "${CFG_OUT}" <<'YAML'

security:
  allowed_paths:
    - "cmd/**"
    - "internal/**"
    - "pkg/**"
    - "migrations/**"
    - "infra/terraform/**"
    - "go.mod"
    - "go.sum"
    - "Dockerfile"
  forbidden_paths:
    - "config.yaml"
    - "config.demo.yaml"
    - "workers/**"
    - "validations/**"
    - ".migrationcore/**"
    - ".git/**"
    - ".github/**"
  max_files_modified: 12
  max_diff_lines: 450
  redact_secrets: true

server:
  host: "127.0.0.1"
  port: 8080
  cors_allowed_origins:
    - "http://localhost:3000"
    - "http://127.0.0.1:3000"
  sqlite_path: ".migrationcore/demo-state.db"
  artifacts_dir: ".migrationcore/demo-runs"
  worktrees_dir: ".migrationcore/demo-worktrees"
  retention_max_runs: 30
YAML

echo "Demo workspace ready at ${DEMO_DIR}"
echo "Demo config written to ${CFG_OUT} (ai.provider=${AI_PROVIDER}, ai.model=${AI_MODEL})"
