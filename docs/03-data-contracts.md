# 03 — Contratos de Dados, Schemas e Algoritmo de Paridade

> **Escopo:** Este documento é a fonte única de verdade para o arquivo declarativo `config.yaml`, para os três contratos JSON trocados entre os componentes (`test-plan.json`, `parity-report.json` e `diagnostic-payload.json`), para a ordem determinística de normalização e para a fórmula matemática do *Parity Score*.

---

## 1. Especificação Completa do `config.yaml`

### 1.1 Exemplo Completo e Comentado

```yaml
schema_version: "1.0"

project:
  name: "orders-service-migration"
  description: "Migracao do microsservico de pedidos (Java Spring Boot -> Go + AWS)"

legacy:
  repo_path: "./examples/orders-legacy"
  language: "java"                    # java | go | typescript | php | python
  framework: "spring-boot"
  build_mode: "dockerfile"            # dockerfile | compose
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  healthcheck:
    path: "/actuator/health"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 60
  env:
    SPRING_PROFILES_ACTIVE: "test"
    ORDER_STORAGE_DIR: "/var/data/invoices"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "SPRING_DATASOURCE_URL"
    migrations_dir: "./examples/orders-legacy/db/migrations"
  extra_containers:
    - name: "legacy-broker"
      image: "rabbitmq:3.13-management-alpine"
      internal_port: 5672
      env_url_var: "RABBITMQ_URL"

target:
  repo_path: "./examples/orders-target"
  language: "go"                      # java | go | typescript | php | python
  framework: "chi"
  build_mode: "dockerfile"
  dockerfile: "Dockerfile"
  context_dir: "."
  internal_port: 8080
  compile_gate_command: "go test ./..."
  healthcheck:
    path: "/healthz"
    expected_status: 200
    interval_ms: 500
    timeout_seconds: 45
  env:
    APP_ENV: "localstack"
  database:
    engine: "postgres"
    image: "postgres:16-alpine"
    db_name: "orders_db"
    user: "orders_user"
    password: "orders_test_password"
    env_url_var: "DATABASE_URL"
    migrations_dir: "./examples/orders-target/migrations"
  terraform:
    enabled: true
    dir: "./examples/orders-target/infra/terraform"
    var_files:
      - "localstack.tfvars"
    env_output_mapping:
      orders_queue_url: "SQS_ORDERS_QUEUE_URL"
      orders_dlq_url: "SQS_ORDERS_DLQ_URL"
      invoices_bucket_name: "S3_INVOICES_BUCKET"
      orders_audit_table: "DYNAMODB_AUDIT_TABLE"

discovery:
  strategy: "hybrid"                  # openapi | treesitter | hybrid
  openapi_path: "./examples/orders-legacy/openapi.yaml"
  include_paths:
    - "src/main/java/**"
    - "internal/**"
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
    - "./examples/shared/seed_customers.sql"
  reset_between_cases: true
  side_effect_settle_ms: 350
  load_profile:
    enabled: true
    duration_seconds: 15
    concurrency: 10
    max_p95_regression_pct: 25.0
    max_error_rate_pct: 0.5

normalization:
  ignore_json_paths:
    - "$.id"
    - "$.order_id"
    - "$.created_at"
    - "$.updated_at"
    - "$.items[*].item_id"
  regex_scrubbers:
    - name: "uuid_v4_or_v7"
      pattern: "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
      replacement: "<UUID>"
    - name: "iso8601_timestamp"
      pattern: "\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d+)?(Z|[+-]\\d{2}:\\d{2})"
      replacement: "<TIMESTAMP>"
  unordered_array_paths:
    - path: "$.items"
      sort_by: "sku"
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

ai:
  provider: "claude-code"             # claude-code | antigravity | gemini-cli | codex | custom
  model: "sonnet"
  timeout_seconds: 180
  max_healing_attempts: 3
  heal_infra_errors: true
  custom:
    command: ""
    args: []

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
    - "workers/**"
    - "validations/**"
    - ".migrationcore/**"
    - ".git/**"
    - ".github/**"
  max_files_modified: 12
  max_diff_lines: 450
  redact_secrets: true
  custom_redact_patterns:
    - "MC_INTERNAL_[A-Z0-9_]+"

server:
  host: "127.0.0.1"
  port: 8080
  cors_allowed_origins:
    - "http://localhost:3000"
    - "http://127.0.0.1:3000"
  sqlite_path: ".migrationcore/state.db"
  artifacts_dir: ".migrationcore/runs"
  worktrees_dir: ".migrationcore/worktrees"
  retention_max_runs: 30
```

### 1.2 Referência de Campos e Validações

| Seção / Campo | Tipo | Obrigatório | Default | Restrição de Validação |
| :--- | :---: | :---: | :---: | :--- |
| `schema_version` | `string` | Sim | `"1.0"` | Deve ser exatamente `"1.0"`. |
| `project.name` | `string` | Sim | — | Regex `^[a-z0-9][a-z0-9-]{1,62}$`. |
| `legacy.repo_path` / `target.repo_path` | `string` | Sim | — | Diretórios existentes; `target` deve ser um repositório Git válido. |
| `legacy.internal_port` / `target.internal_port` | `integer` | Sim | `8080` | `1 <= port <= 65535`. |
| `target.compile_gate_command` | `string` | Não | `""` | Comando validado em lista de tokens sem metacaracteres de shell (`;`, `&&`, `|`). |
| `discovery.strategy` | `enum` | Sim | `"hybrid"` | `openapi`, `treesitter` ou `hybrid`. |
| `infrastructure.container_limits.memory_mb` | `integer` | Não | `1024` | `256 <= memory_mb <= 16384`. |
| `infrastructure.localstack.services` | `[]string` | Condicional | `["sqs","s3","dynamodb"]` | Somente serviços suportados no LocalStack Community (`sqs`, `s3`, `dynamodb`, `sns`). |
| `validation.side_effect_settle_ms` | `integer` | Não | `300` | `0 <= ms <= 10000` (tempo para consumidores locais gravarem em SQS/S3/DynamoDB). |
| `normalization.float_epsilon` | `float` | Não | `0.0001` | `>= 0.0`. |
| `parity_score.min_score` | `float` | Sim | `98.0` | `0.0 <= min_score <= 100.0`. |
| `parity_score.weights` | `map[string]float` | Sim | Valores padrão | Soma dos pesos não nulos deve ser `1.0` ($\pm 0.001$). |
| `ai.provider` | `enum` | Sim | — | `claude-code`, `antigravity`, `gemini-cli`, `codex` ou `custom`. |
| `ai.max_healing_attempts` | `integer` | Sim | `3` | `0 <= attempts <= 10`. |
| `security.max_files_modified` | `integer` | Não | `15` | `1 <= n <= 50`. |
| `security.max_diff_lines` | `integer` | Não | `500` | `10 <= n <= 5000`. |
| `server.host` | `string` | Não | `"127.0.0.1"` | Recomendado loopback local por segurança. |

---

## 2. Contrato `test-plan.json` (Saída de `workers/`)

### 2.1 JSON Schema (Draft 2020-12)

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://migrationcore.local/schemas/test-plan-v1.json",
  "title": "MigrationCore Test Plan",
  "type": "object",
  "required": ["schema_version", "run_id", "generated_at", "source_contracts", "seed", "cases", "load_scenarios"],
  "additionalProperties": false,
  "properties": {
    "schema_version": { "const": "1.0" },
    "run_id": { "type": "string", "format": "uuid" },
    "generated_at": { "type": "string", "format": "date-time" },
    "source_contracts": {
      "type": "object",
      "required": ["http_routes", "postgres_tables", "aws_resources", "env_vars"],
      "properties": {
        "http_routes": {
          "type": "array",
          "items": {
            "type": "object",
            "required": ["method", "path", "source_origin"],
            "properties": {
              "method": { "enum": ["GET", "POST", "PUT", "PATCH", "DELETE"] },
              "path": { "type": "string" },
              "source_origin": { "enum": ["openapi", "treesitter", "both"] },
              "request_schema": { "type": "object" },
              "response_statuses": { "type": "array", "items": { "type": "integer" } }
            }
          }
        },
        "postgres_tables": { "type": "array", "items": { "type": "string" } },
        "aws_resources": {
          "type": "object",
          "required": ["sqs_queues", "s3_buckets", "dynamodb_tables"],
          "properties": {
            "sqs_queues": { "type": "array", "items": { "type": "string" } },
            "s3_buckets": { "type": "array", "items": { "type": "string" } },
            "dynamodb_tables": { "type": "array", "items": { "type": "string" } }
          }
        },
        "env_vars": { "type": "array", "items": { "type": "string" } }
      }
    },
    "seed": {
      "type": "object",
      "required": ["sql_files", "reset_between_cases"],
      "properties": {
        "sql_files": { "type": "array", "items": { "type": "string" } },
        "reset_between_cases": { "type": "boolean" }
      }
    },
    "cases": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["id", "name", "blocking", "weight", "reset_state_before", "request", "side_effect_probes"],
        "properties": {
          "id": { "type": "string" },
          "name": { "type": "string" },
          "blocking": { "type": "boolean" },
          "weight": { "type": "number", "minimum": 0 },
          "reset_state_before": { "type": "boolean" },
          "request": {
            "type": "object",
            "required": ["method", "path", "headers", "query", "body"],
            "properties": {
              "method": { "enum": ["GET", "POST", "PUT", "PATCH", "DELETE"] },
              "path": { "type": "string" },
              "headers": { "type": "object", "additionalProperties": { "type": "string" } },
              "query": { "type": "object", "additionalProperties": { "type": "string" } },
              "body": {}
            }
          },
          "side_effect_probes": {
            "type": "object",
            "required": ["postgres_tables", "sqs_queues", "s3_buckets", "dynamodb_tables"],
            "properties": {
              "postgres_tables": { "type": "array", "items": { "type": "string" } },
              "sqs_queues": { "type": "array", "items": { "type": "string" } },
              "s3_buckets": { "type": "array", "items": { "type": "string" } },
              "dynamodb_tables": { "type": "array", "items": { "type": "string" } }
            }
          },
          "normalization_overrides": {
            "type": "object",
            "properties": {
              "ignore_json_paths": { "type": "array", "items": { "type": "string" } }
            }
          }
        }
      }
    },
    "load_scenarios": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "method", "path", "headers", "body", "duration_seconds", "concurrency"],
        "properties": {
          "id": { "type": "string" },
          "method": { "enum": ["GET", "POST", "PUT", "PATCH", "DELETE"] },
          "path": { "type": "string" },
          "headers": { "type": "object", "additionalProperties": { "type": "string" } },
          "body": {},
          "duration_seconds": { "type": "integer", "minimum": 1 },
          "concurrency": { "type": "integer", "minimum": 1 }
        }
      }
    }
  }
}
```

### 2.2 Exemplo Concreto (`test-plan.json`)

```json
{
  "schema_version": "1.0",
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "generated_at": "2026-12-07T21:05:12Z",
  "source_contracts": {
    "http_routes": [
      {
        "method": "POST",
        "path": "/v1/orders",
        "source_origin": "both",
        "response_statuses": [201, 422]
      },
      {
        "method": "GET",
        "path": "/v1/orders/{id}",
        "source_origin": "both",
        "response_statuses": [200, 404]
      }
    ],
    "postgres_tables": ["customers", "orders", "order_items"],
    "aws_resources": {
      "sqs_queues": ["orders-created", "orders-created-dlq"],
      "s3_buckets": ["orders-invoices"],
      "dynamodb_tables": ["orders-audit"]
    },
    "env_vars": ["DATABASE_URL", "SQS_ORDERS_QUEUE_URL", "S3_INVOICES_BUCKET", "DYNAMODB_AUDIT_TABLE"]
  },
  "seed": {
    "sql_files": ["./examples/shared/seed_customers.sql"],
    "reset_between_cases": true
  },
  "cases": [
    {
      "id": "TC-001",
      "name": "Create order with two items emits SQS event, S3 invoice and DynamoDB audit",
      "blocking": true,
      "weight": 2.0,
      "reset_state_before": true,
      "request": {
        "method": "POST",
        "path": "/v1/orders",
        "headers": {
          "Content-Type": "application/json",
          "X-Idempotency-Key": "idem-001"
        },
        "query": {},
        "body": {
          "customer_id": "cust-100",
          "currency": "BRL",
          "items": [
            { "sku": "SKU-BOOK-01", "quantity": 2, "unit_price": 49.90 },
            { "sku": "SKU-PEN-02", "quantity": 1, "unit_price": 10.00 }
          ]
        }
      },
      "side_effect_probes": {
        "postgres_tables": ["orders", "order_items"],
        "sqs_queues": ["orders-created", "orders-created-dlq"],
        "s3_buckets": ["orders-invoices"],
        "dynamodb_tables": ["orders-audit"]
      },
      "normalization_overrides": {
        "ignore_json_paths": ["$.invoice_url"]
      }
    },
    {
      "id": "TC-002",
      "name": "Create order with empty items returns 422 validation error without DB writes",
      "blocking": true,
      "weight": 1.0,
      "reset_state_before": true,
      "request": {
        "method": "POST",
        "path": "/v1/orders",
        "headers": { "Content-Type": "application/json" },
        "query": {},
        "body": {
          "customer_id": "cust-100",
          "currency": "BRL",
          "items": []
        }
      },
      "side_effect_probes": {
        "postgres_tables": ["orders", "order_items"],
        "sqs_queues": ["orders-created", "orders-created-dlq"],
        "s3_buckets": [],
        "dynamodb_tables": ["orders-audit"]
      }
    }
  ],
  "load_scenarios": [
    {
      "id": "LOAD-001",
      "method": "GET",
      "path": "/v1/orders/ord-seed-001",
      "headers": { "Accept": "application/json" },
      "body": null,
      "duration_seconds": 15,
      "concurrency": 10
    }
  ]
}
```

---

## 3. Contrato `parity-report.json` (Saída de `validations/`)

### 3.1 JSON Schema (Draft 2020-12)

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://migrationcore.local/schemas/parity-report-v1.json",
  "title": "MigrationCore Parity Report",
  "type": "object",
  "required": ["schema_version", "run_id", "iteration", "commit_sha", "status", "summary", "dimensions", "cases", "load_metrics", "infra_diagnostics"],
  "additionalProperties": false,
  "properties": {
    "schema_version": { "const": "1.0" },
    "run_id": { "type": "string", "format": "uuid" },
    "iteration": { "type": "integer", "minimum": 1 },
    "commit_sha": { "type": "string" },
    "status": { "enum": ["PASSED", "FAILED", "COMPILE_ERROR", "INFRA_ERROR"] },
    "summary": {
      "type": "object",
      "required": ["parity_score", "passed", "total_cases", "passed_cases", "failed_cases", "blocking_mismatches", "duration_ms"],
      "properties": {
        "parity_score": { "type": "number", "minimum": 0, "maximum": 100 },
        "passed": { "type": "boolean" },
        "total_cases": { "type": "integer" },
        "passed_cases": { "type": "integer" },
        "failed_cases": { "type": "integer" },
        "blocking_mismatches": { "type": "integer" },
        "duration_ms": { "type": "integer" }
      }
    },
    "dimensions": {
      "type": "object",
      "required": ["http", "postgres", "sqs", "s3", "dynamodb", "latency"],
      "additionalProperties": {
        "type": "object",
        "required": ["active", "configured_weight", "effective_weight", "raw_score", "weighted_contribution", "checks_passed", "checks_total"],
        "properties": {
          "active": { "type": "boolean" },
          "configured_weight": { "type": "number" },
          "effective_weight": { "type": "number" },
          "raw_score": { "type": "number" },
          "weighted_contribution": { "type": "number" },
          "checks_passed": { "type": "integer" },
          "checks_total": { "type": "integer" }
        }
      }
    },
    "cases": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["case_id", "case_name", "passed", "blocking", "case_score", "http", "side_effects"],
        "properties": {
          "case_id": { "type": "string" },
          "case_name": { "type": "string" },
          "passed": { "type": "boolean" },
          "blocking": { "type": "boolean" },
          "case_score": { "type": "number" },
          "http": {
            "type": "object",
            "required": ["matched", "legacy_status", "target_status", "legacy_latency_ms", "target_latency_ms", "legacy_body", "target_body", "json_diffs", "header_diffs", "normalized_fields"]
          },
          "side_effects": {
            "type": "object",
            "required": ["postgres", "sqs", "s3", "dynamodb"]
          }
        }
      }
    },
    "load_metrics": {
      "type": "object",
      "required": ["enabled", "passed", "legacy_p50_ms", "target_p50_ms", "legacy_p95_ms", "target_p95_ms", "legacy_p99_ms", "target_p99_ms", "legacy_error_rate_pct", "target_error_rate_pct"]
    },
    "infra_diagnostics": {
      "type": "object",
      "required": ["tflocal_applied", "tflocal_resources_count", "legacy_logs_tail", "target_logs_tail"]
    }
  }
}
```

### 3.2 Exemplo Concreto (`parity-report.json`)

```json
{
  "schema_version": "1.0",
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "commit_sha": "8d4a21f9c3e0b771a8f9102d11c4f9b6e0123456",
  "status": "FAILED",
  "summary": {
    "parity_score": 68.42,
    "passed": false,
    "total_cases": 2,
    "passed_cases": 1,
    "failed_cases": 1,
    "blocking_mismatches": 2,
    "duration_ms": 28410
  },
  "dimensions": {
    "http": { "active": true, "configured_weight": 0.40, "effective_weight": 0.40, "raw_score": 50.0, "weighted_contribution": 20.0, "checks_passed": 1, "checks_total": 2 },
    "postgres": { "active": true, "configured_weight": 0.25, "effective_weight": 0.25, "raw_score": 100.0, "weighted_contribution": 25.0, "checks_passed": 2, "checks_total": 2 },
    "sqs": { "active": true, "configured_weight": 0.15, "effective_weight": 0.15, "raw_score": 50.0, "weighted_contribution": 7.5, "checks_passed": 1, "checks_total": 2 },
    "s3": { "active": true, "configured_weight": 0.10, "effective_weight": 0.10, "raw_score": 100.0, "weighted_contribution": 10.0, "checks_passed": 1, "checks_total": 1 },
    "dynamodb": { "active": true, "configured_weight": 0.05, "effective_weight": 0.05, "raw_score": 100.0, "weighted_contribution": 5.0, "checks_passed": 2, "checks_total": 2 },
    "latency": { "active": true, "configured_weight": 0.05, "effective_weight": 0.05, "raw_score": 18.4, "weighted_contribution": 0.92, "checks_passed": 0, "checks_total": 1 }
  },
  "cases": [
    {
      "case_id": "TC-001",
      "case_name": "Create order with two items emits SQS event, S3 invoice and DynamoDB audit",
      "passed": false,
      "blocking": true,
      "case_score": 68.42,
      "http": {
        "matched": false,
        "legacy_status": 201,
        "target_status": 201,
        "legacy_latency_ms": 18.4,
        "target_latency_ms": 11.2,
        "legacy_body": {
          "order_id": "<UUID>",
          "status": "CONFIRMED",
          "total_amount": 109.8,
          "currency": "BRL"
        },
        "target_body": {
          "order_id": "<UUID>",
          "status": "PENDING",
          "total_amount": 109.8,
          "currency": "BRL"
        },
        "json_diffs": [
          {
            "path": "$.status",
            "kind": "value_mismatch",
            "legacy_value": "CONFIRMED",
            "target_value": "PENDING"
          }
        ],
        "header_diffs": [],
        "normalized_fields": ["$.order_id", "$.created_at"]
      },
      "side_effects": {
        "postgres": {
          "matched": true,
          "table_diffs": [
            { "table": "orders", "legacy_delta_rows": 1, "target_delta_rows": 1, "row_mismatches": [] },
            { "table": "order_items", "legacy_delta_rows": 2, "target_delta_rows": 2, "row_mismatches": [] }
          ]
        },
        "sqs": {
          "matched": false,
          "queue_diffs": [
            {
              "queue": "orders-created",
              "legacy_messages_count": 1,
              "target_messages_count": 0,
              "dlq_name": "orders-created-dlq",
              "target_dlq_count": 1,
              "reason": "Target message routed to DLQ due to missing attribute event_type"
            }
          ]
        },
        "s3": {
          "matched": true,
          "bucket_diffs": [
            {
              "bucket": "orders-invoices",
              "legacy_objects": 1,
              "target_objects": 1,
              "content_type_matched": true,
              "size_bytes_delta": 0,
              "sha256_matched": true
            }
          ]
        },
        "dynamodb": {
          "matched": true,
          "table_diffs": [
            { "table": "orders-audit", "legacy_items_delta": 1, "target_items_delta": 1, "item_mismatches": [] }
          ]
        }
      }
    },
    {
      "case_id": "TC-002",
      "case_name": "Create order with empty items returns 422 validation error without DB writes",
      "passed": true,
      "blocking": true,
      "case_score": 100.0,
      "http": {
        "matched": true,
        "legacy_status": 422,
        "target_status": 422,
        "legacy_latency_ms": 6.1,
        "target_latency_ms": 2.9,
        "legacy_body": { "error": "items must not be empty" },
        "target_body": { "error": "items must not be empty" },
        "json_diffs": [],
        "header_diffs": [],
        "normalized_fields": []
      },
      "side_effects": {
        "postgres": { "matched": true, "table_diffs": [] },
        "sqs": { "matched": true, "queue_diffs": [] },
        "s3": { "matched": true, "bucket_diffs": [] },
        "dynamodb": { "matched": true, "table_diffs": [] }
      }
    }
  ],
  "load_metrics": {
    "enabled": true,
    "passed": false,
    "legacy_p50_ms": 14.2,
    "target_p50_ms": 9.8,
    "legacy_p95_ms": 28.0,
    "target_p95_ms": 41.5,
    "legacy_p99_ms": 39.1,
    "target_p99_ms": 62.0,
    "legacy_error_rate_pct": 0.0,
    "target_error_rate_pct": 0.0
  },
  "infra_diagnostics": {
    "tflocal_applied": true,
    "tflocal_resources_count": 6,
    "legacy_logs_tail": ["[INFO] Order confirmed customer=cust-100"],
    "target_logs_tail": ["[WARN] sqs publish failed: MissingRequiredAttribute event_type; sent to DLQ"]
  }
}
```

---

## 4. Contrato `diagnostic-payload.json` (Entrada do Adaptador BYO-CLI)

Este payload é gerado por `backend/` após a sanitização de segredos e entregue à CLI local na `git worktree`.

### 4.1 JSON Schema (Draft 2020-12)

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://migrationcore.local/schemas/diagnostic-payload-v1.json",
  "title": "MigrationCore BYO-CLI Diagnostic Payload",
  "type": "object",
  "required": [
    "schema_version", "run_id", "iteration", "target_worktree",
    "failure_category", "parity_score_current", "parity_score_best",
    "previous_attempts", "prioritized_failures", "agent_constraints"
  ],
  "additionalProperties": false,
  "properties": {
    "schema_version": { "const": "1.0" },
    "run_id": { "type": "string", "format": "uuid" },
    "iteration": { "type": "integer", "minimum": 1 },
    "target_worktree": { "type": "string" },
    "failure_category": { "enum": ["compile_error", "infra_error", "parity_mismatch"] },
    "parity_score_current": { "type": "number" },
    "parity_score_best": { "type": "number" },
    "previous_attempts": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["attempt_number", "commit_sha", "summary", "outcome", "rollback_reason"],
        "properties": {
          "attempt_number": { "type": "integer" },
          "commit_sha": { "type": "string" },
          "summary": { "type": "string" },
          "outcome": { "type": "string" },
          "rollback_reason": { "type": ["string", "null"] }
        }
      }
    },
    "prioritized_failures": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["case_id", "severity", "dimension", "request", "legacy_observed", "target_observed", "json_diff", "side_effect_diff", "redacted_logs", "suspected_target_files"],
        "properties": {
          "case_id": { "type": "string" },
          "severity": { "enum": ["blocking", "non_blocking"] },
          "dimension": { "enum": ["http", "postgres", "sqs", "s3", "dynamodb", "latency", "build", "terraform"] },
          "request": { "type": "object" },
          "legacy_observed": { "type": "object" },
          "target_observed": { "type": "object" },
          "json_diff": { "type": "array" },
          "side_effect_diff": { "type": "object" },
          "redacted_logs": { "type": "array", "items": { "type": "string" } },
          "suspected_target_files": { "type": "array", "items": { "type": "string" } }
        }
      }
    },
    "agent_constraints": {
      "type": "object",
      "required": ["allowed_paths", "forbidden_paths", "max_files_modified", "max_diff_lines", "verification_command"],
      "properties": {
        "allowed_paths": { "type": "array", "items": { "type": "string" } },
        "forbidden_paths": { "type": "array", "items": { "type": "string" } },
        "max_files_modified": { "type": "integer" },
        "max_diff_lines": { "type": "integer" },
        "verification_command": { "type": "string" }
      }
    }
  }
}
```

### 4.2 Exemplo Concreto (`diagnostic-payload.json`)

```json
{
  "schema_version": "1.0",
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "target_worktree": "/abs/.migrationcore/worktrees/0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "failure_category": "parity_mismatch",
  "parity_score_current": 68.42,
  "parity_score_best": 68.42,
  "previous_attempts": [],
  "prioritized_failures": [
    {
      "case_id": "TC-001",
      "severity": "blocking",
      "dimension": "http",
      "request": {
        "method": "POST",
        "path": "/v1/orders",
        "body": { "customer_id": "cust-100", "currency": "BRL", "items": [{ "sku": "SKU-BOOK-01", "quantity": 2, "unit_price": 49.9 }] }
      },
      "legacy_observed": { "status": 201, "body": { "status": "CONFIRMED", "total_amount": 109.8 } },
      "target_observed": { "status": 201, "body": { "status": "PENDING", "total_amount": 109.8 } },
      "json_diff": [
        { "path": "$.status", "kind": "value_mismatch", "legacy_value": "CONFIRMED", "target_value": "PENDING" }
      ],
      "side_effect_diff": {
        "sqs": { "queue": "orders-created", "legacy_messages_count": 1, "target_messages_count": 0, "target_dlq_count": 1 }
      },
      "redacted_logs": [
        "[WARN] sqs publish failed: MissingRequiredAttribute event_type; sent to DLQ"
      ],
      "suspected_target_files": [
        "internal/orders/handler.go",
        "internal/orders/sqs_publisher.go"
      ]
    }
  ],
  "agent_constraints": {
    "allowed_paths": ["cmd/**", "internal/**", "pkg/**", "migrations/**", "infra/terraform/**", "go.mod", "go.sum", "Dockerfile"],
    "forbidden_paths": ["config.yaml", "workers/**", "validations/**", ".migrationcore/**", ".git/**", ".github/**"],
    "max_files_modified": 12,
    "max_diff_lines": 450,
    "verification_command": "go test ./..."
  }
}
```

---

## 5. Pipeline Determinístico de Normalização e Fórmula do *Parity Score*

### 5.1 Ordem de Operações do Normalizador

Para que a comparação entre `legacy` e `target` seja reproduzível, `validations/internal/normalizer` aplica exatamente esta sequência:
1. **Filtragem de Headers:** Mantém apenas headers listados em `normalization.header_whitelist` (comparação case-insensitive de nomes).
2. **Remoção/Mascaramento por JSONPath:** Aplica `normalization.ignore_json_paths` somado a `case.normalization_overrides.ignore_json_paths`, substituindo nós encontrados pelo marcador literal `"<IGNORED>"` e registrando os paths em `normalized_fields`.
3. **Regex Scrubbers:** Percorre strings restantes aplicando em ordem `normalization.regex_scrubbers` (ex.: UUIDs $\to$ `"<UUID>"`, ISO-8601 $\to$ `"<TIMESTAMP>"`).
4. **Ordenação de Arrays Não-Ordenados:** Para cada regra em `normalization.unordered_array_paths`, ordena lexicograficamente os objetos pelo campo `sort_by`.
5. **Comparação com Tolerância:** Números em ponto flutuante são comparados com $|a - b| \le \text{float\_epsilon}$; timestamps válidos não mascarados são aceitos se $|\Delta t| \le \text{timestamp\_tolerance\_ms}$.

### 5.2 Fórmula Matemática do *Parity Score*

Seja $D = \{\text{http}, \text{postgres}, \text{sqs}, \text{s3}, \text{dynamodb}, \text{latency}\}$ o conjunto de dimensões e $A \subseteq D$ o subconjunto de dimensões ativas nesta execução (dimensões com $\text{checks\_total} > 0$).

1. **Peso Efetivo Renormalizado** (garante que um projeto sem S3/DynamoDB ainda chegue a `100.0`):
   $$w^{\text{eff}}_d = \frac{w_d}{\sum_{k \in A} w_k} \quad \forall d \in A$$
2. **Score Bruto por Dimensão** ($0 \le S_d \le 100$):
   - Para dimensões funcionais (`http`, `postgres`, `sqs`, `s3`, `dynamodb`):
     $$S_d = 100 \times \frac{\sum_{c \in C_d} \text{weight}(c) \cdot \text{match\_ratio}(c, d)}{\sum_{c \in C_d} \text{weight}(c)}$$
   - Para `latency` (quando `load_profile.enabled = true`):
     - Se $\text{error\_rate\_target} > \text{max\_error\_rate\_pct}$, então $S_{\text{latency}} = 0$.
     - Caso contrário, seja $\Delta p95 = \max\left(0, \frac{\text{p95}_{\text{target}} - \text{p95}_{\text{legacy}}}{\max(\text{p95}_{\text{legacy}}, 1)} \times 100\right)$. Se $\Delta p95 \le \text{max\_p95\_regression\_pct}$, $S_{\text{latency}} = 100$; acima do limite, decai linearmente até $0$ no dobro da regressão permitida.
3. **Parity Score Global:**
   $$\text{ParityScore} = \sum_{d \in A} \left(w^{\text{eff}}_d \cdot S_d\right)$$
4. **Critério de Aprovação (`VERIFIED`):**
   $$\text{passed} = \left(\text{ParityScore} \ge \text{parity\_score.min\_score}\right) \land \left(\neg \text{fail\_on\_blocking\_mismatch} \lor \text{blocking\_mismatches} == 0\right)$$
