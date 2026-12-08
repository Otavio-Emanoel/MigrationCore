# 01 — Arquitetura do Sistema (MigrationCore)

> **Escopo:** Este documento define a arquitetura de referência do **MigrationCore** — o motor local de validação de paridade comportamental e auto-reparo (*self-healing*) via BYO-CLI para migrações de microsserviços. Ele cobre o modelo C4 (Contexto, Containers e Componentes), as fronteiras entre `backend/`, `workers/`, `validations/` e `frontend/`, o protocolo de comunicação interna (IPC + HTTP/SSE) e o schema completo do banco de estado local embarcado em SQLite.

---

## 1. Visão Geral e Invariantes Arquiteturais

O MigrationCore opera integralmente na máquina do desenvolvedor (ou em um runner de CI/CD com Docker Engine disponível), garantindo privacidade do código-fonte e reaproveitamento das sessões locais de agentes de IA (modelo *Bring-Your-Own-CLI*).

**Invariantes do Sistema:**
1. **Imutabilidade do Legado:** O repositório legado (`legacy`) nunca recebe escritas, patches ou comandos mutáveis; seus volumes são montados em modo somente leitura (`:ro`) nos containers.
2. **Isolamento do Alvo:** Toda modificação automática realizada por agentes BYO-CLI ocorre exclusivamente em uma `git worktree` efêmera isolada sob `.migrationcore/worktrees/<run_id>/`, nunca diretamente no working directory principal do usuário até exportação explícita.
3. **Execução Determinística em Subprocessos:** `backend/` invoca `mc-worker` (`workers/`) e `mc-validator` (`validations/`) diretamente via `exec.CommandContext`, sem shell intermediário (`/bin/sh -c`), comunicando progresso via NDJSON em `stdout` e artefatos atômicos em disco.
4. **Oráculo Comportamental Empírico:** Nenhuma correção de IA é considerada válida pela compilação isolada; a aprovação exige subida de infraestrutura efêmera (*Testcontainers + LocalStack + Terraform*) e cálculo positivo do *Parity Score*.

---

## 2. Modelo C4 — Contexto e Containers

### 2.1 Diagrama de Contexto e Containers (Níveis 1 e 2)

```mermaid
flowchart TD
    Dev["Engenheiro / Desenvolvedor (Browser e Terminal)"]
    LegacyRepo["Repositorio Legado (Somente Leitura)"]
    TargetRepo["Repositorio Alvo (Git Worktree Isolada)"]
    ConfigFile["Arquivo config.yaml"]
    DockerDaemon["Docker Engine (Containers, Redes Internas e Ryuk)"]
    LocalCLI["CLI de IA Local (Claude Code, Antigravity, Gemini CLI, Codex)"]

    subgraph MC["MigrationCore (Host Local)"]
        Frontend["frontend/ (Next.js App Router + Tailwind - :3000)"]
        Backend["backend/ (mc-server Go Orchestrator - :8080)"]
        Workers["workers/ (mc-worker Go Binary)"]
        Validations["validations/ (mc-validator Go Binary)"]
        SQLiteDB["SQLite WAL (.migrationcore/state.db)"]
        ArtifactsDir["Artefatos de Execucao (.migrationcore/runs/)"]
    end

    Dev -->|"HTTP / SSE (Control Plane)"| Frontend
    Dev -->|"Edita configuracao"| ConfigFile
    Frontend -->|"REST API + SSE (/api/v1)"| Backend
    Backend -->|"Le configuracao"| ConfigFile
    Backend -->|"Persiste runs, diffs e eventos"| SQLiteDB
    Backend -->|"Le e grava artefatos JSON"| ArtifactsDir
    Backend -->|"exec.CommandContext + NDJSON"| Workers
    Backend -->|"exec.CommandContext + NDJSON"| Validations
    Backend -->|"Headless CLI (Setpgid)"| LocalCLI
    LocalCLI -->|"Le diagnostico e aplica patch"| TargetRepo
    Workers -->|"Analise estatica (AST / OpenAPI / SQL)"| LegacyRepo
    Workers -->|"Analise estatica (AST / OpenAPI / SQL)"| TargetRepo
    Workers -->|"Escreve test-plan.json"| ArtifactsDir
    Validations -->|"Le test-plan.json e escreve parity-report.json"| ArtifactsDir
    Validations -->|"Monta :ro e builda imagens"| LegacyRepo
    Validations -->|"Builda e valida worktree"| TargetRepo
    Validations -->|"Testcontainers + tflocal + Docker API"| DockerDaemon
```

---

## 3. Modelo C4 — Componentes por Diretório (Nível 3)

### 3.1 `backend/` — Motor Central de Orquestração (`mc-server`)

Escrito em **Go 1.24+**, atua como único dono da máquina de estados, do banco SQLite e da governança de subprocessos.

```mermaid
flowchart LR
    subgraph Backend["backend/ (mc-server)"]
        API["internal/api (REST + SSE Broker)"]
        ConfigMgr["internal/config (Parser e Validador config.yaml)"]
        Orchestrator["internal/orchestrator (Maquina de Estados - 12 Estados)"]
        ProcessMgr["internal/runner (Supervisor mc-worker e mc-validator)"]
        WorktreeMgr["internal/worktree (Git Worktree e Guardiao de Diff)"]
        AgentRunner["internal/agent (Adaptadores BYO-CLI Headless)"]
        Redactor["internal/security (Redator de Segredos e PII)"]
        Store["internal/store (SQLite WAL Repository e Migrations)"]
    end

    API --> Store
    API --> Orchestrator
    API --> ConfigMgr
    Orchestrator --> ProcessMgr
    Orchestrator --> WorktreeMgr
    Orchestrator --> AgentRunner
    Orchestrator --> Store
    AgentRunner --> Redactor
    ProcessMgr --> Redactor
    WorktreeMgr --> Redactor
```

| Pacote / Diretório | Responsabilidade Exata |
| :--- | :--- |
| `backend/cmd/mc-server` | Ponto de entrada HTTP/SSE e inicialização de flags (`--config`, `--addr`, `--data-dir`). |
| `backend/internal/config` | Carregamento, validação estrita de schema e persistência segura de `config.yaml`. |
| `backend/internal/orchestrator` | Máquina de estados determinística (`IDLE` até `VERIFIED`/`FAILED`/`CANCELLED`), controle de concorrência (1 run ativo por projeto, `errgroup`), rollback automático e limites de retry. |
| `backend/internal/store` | Camada de acesso ao SQLite (`modernc.org/sqlite`) em modo WAL, execução de migrations embarcadas (`embed.FS`) e consulta de histórico/replay SSE. |
| `backend/internal/runner` | Execução direta (`exec.CommandContext` + `Setpgid`) de `mc-worker` e `mc-validator`, decodificação do stream NDJSON e captura de `stderr`. |
| `backend/internal/worktree` | Criação de `git worktree` por `run_id`, registro de `target_best_sha`, validação pós-edição (`git status --porcelain`, verificação de symlinks e path allowlist/denylist), rollback e geração de `.patch`/branch final. |
| `backend/internal/agent` | Interface `AgentRunner` e adaptadores concretos (`claude-code`, `antigravity`, `gemini-cli`, `codex`, `custom`), checagem *preflight* (`exec.LookPath`), montagem de `diagnostic-payload.json` e captura de saída em streaming. |
| `backend/internal/security` | Motor de sanitização e redação de segredos (tokens, senhas, strings `.env`, alta entropia) aplicado a prompts, logs persistidos e eventos SSE. |
| `backend/internal/api` | Servidor HTTP `net/http` (Go stdlib router), endpoints `/api/v1/*`, respostas RFC 7807 (`application/problem+json`), broker SSE com replay via `Last-Event-ID` e middleware CORS local. |

### 3.2 `workers/` — Descoberta de Contratos e Análise Estática (`mc-worker`)

Binário Go independente responsável por transformar código-fonte e especificações estáticas em um plano de teste determinístico (`test-plan.json`).

| Pacote / Diretório | Responsabilidade Exata |
| :--- | :--- |
| `workers/cmd/mc-worker` | CLI com subcomando `discover --config <path> --run-id <uuid> --out <path>`. |
| `workers/internal/parser/openapi` | Parser de especificações OpenAPI 3.0/3.1 (`openapi.yaml`, `swagger.json`) para extração de rotas, parâmetros, headers e schemas JSON. |
| `workers/internal/parser/treesitter` | Extratores baseados em `tree-sitter` (Go, Java/Spring Boot, TypeScript/Express) para descoberta de endpoints, DTOs, variáveis de ambiente e chamadas a SDKs AWS/DB quando não há OpenAPI completo. |
| `workers/internal/parser/sql` | Parser de arquivos DDL e migrations SQL (`CREATE TABLE`, constraints, índices) para identificar tabelas monitoradas pelos probes de efeitos colaterais. |
| `workers/internal/parser/iac` | Inspetor de manifests Terraform (`*.tf`) e arquivos `docker-compose*.yml` para mapear filas SQS, DLQs, buckets S3, tabelas DynamoDB e variáveis de ambiente. |
| `workers/internal/planner` | Consolidador de contratos (Legado $\cap$ Alvo) que gera casos de teste positivos, casos de borda/erro (4xx/422), probes de efeitos colaterais e cenários de carga em `test-plan.json`. |

### 3.3 `validations/` — Executor Efêmero e Motor de Paridade (`mc-validator`)

Binário Go independente que provisiona o ambiente *twin* isolado, executa testes diferenciais e calcula o *Parity Score*.

| Pacote / Diretório | Responsabilidade Exata |
| :--- | :--- |
| `validations/cmd/mc-validator` | CLI com subcomando `run --config <path> --plan <path> --target-dir <worktree> --run-id <uuid> --iteration <N> --out <path>`. |
| `validations/internal/gate` | Portão *fail-fast* de compilação/lint/unit tests locais no worktree alvo antes de alocar containers Docker. |
| `validations/internal/twin` | Gerenciador de ciclo de vida via `testcontainers-go` e Docker SDK: criação de redes isoladas (`internal: true`), containers PostgreSQL independentes, containers da aplicação legado e alvo, healthchecks HTTP e limpeza por labels/Ryuk. |
| `validations/internal/tflocal` | Orquestrador do LocalStack Community (`sqs`, `s3`, `dynamodb`) e execução isolada de `tflocal init` + `tflocal apply -auto-approve` com coleta de outputs (URLs de filas, nomes de buckets/tabelas). |
| `validations/internal/replay` | Executor paralelo de requisições HTTP idênticas contra `legacy` e `target` (com isolamento de estado via prefixo/seed ou snapshot por caso) e runner de carga (`load_scenarios`) para coleta de `p50`/`p95`/`p99`. |
| `validations/internal/probes` | Coletores de efeitos colaterais pós-requisição: snapshot diff de linhas no PostgreSQL, inspeção de mensagens em filas SQS e DLQs, hashes SHA-256/metadata de objetos no S3 e leitura de itens no DynamoDB. |
| `validations/internal/normalizer` | Pipeline determinístico de normalização (JSONPath ignore, regex scrubbers, ordenação de arrays configuráveis, tolerância numérica e temporal, whitelist de headers). |
| `validations/internal/scorer` | Motor matemático de cálculo do *Parity Score* ponderado por dimensão, classificação de divergências bloqueantes e gravação atômica de `parity-report.json`. |

### 3.4 `frontend/` — Control Plane Web

Aplicação **Next.js (App Router)** com **TypeScript** e **Tailwind CSS**, consumindo exclusivamente a API REST e o stream SSE de `backend/`.

| Diretório | Responsabilidade Exata |
| :--- | :--- |
| `frontend/src/app/` | Rotas App Router: `/` (Dashboard de Runs), `/runs/[runId]` (Parity Score Breakdown), `/runs/[runId]/cases/[caseId]` (Diff Inspector) e `/runs/[runId]/healing` (Timeline de Self-Healing). |
| `frontend/src/lib/api.ts` | Cliente HTTP tipado para `/api/v1/*` com tratamento padronizado de `application/problem+json`. |
| `frontend/src/hooks/useRunStream.ts` | Hook React sobre `EventSource` com reconexão automática, deduplicação por `seq` e buffer de logs em tempo real. |
| `frontend/src/components/` | Componentes de visualização: gauge do Parity Score, árvore de diff JSON lado a lado, inspetor de side-effects (SQL/SQS/S3/DynamoDB), painel de preflight e editor/visualizador de `config.yaml`. |

---

## 4. Protocolo de Comunicação Interna (IPC e Rede)

### 4.1 Contrato de Subprocessos (`backend/` $\leftrightarrow$ `workers/` e `validations/`)

O `backend/` nunca importa lógica pesada de AST ou Docker diretamente para manter limites rígidos de memória, timeout e isolamento de falhas. A comunicação ocorre por **invocação CLI + NDJSON em `stdout` + arquivos JSON atômicos**:

1. **Invocação:**
   - Worker: `mc-worker discover --config /abs/config.yaml --run-id <uuid> --out /abs/.migrationcore/runs/<run_id>/test-plan.json`
   - Validator: `mc-validator run --config /abs/config.yaml --plan /abs/.migrationcore/runs/<run_id>/test-plan.json --target-dir /abs/.migrationcore/worktrees/<run_id> --run-id <uuid> --iteration 1 --out /abs/.migrationcore/runs/<run_id>/parity-report-iter-1.json`

2. **Envelope NDJSON em `stdout` (1 objeto JSON por linha, sem pretty-print):**
```json
{
  "ts": "2026-12-07T21:10:04.123456789Z",
  "level": "info",
  "component": "validator",
  "event": "stage.progress",
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "data": {
    "stage": "tflocal_apply",
    "message": "Applied 6 AWS resources in LocalStack (sqs: 2, s3: 1, dynamodb: 1)",
    "percent": 45
  }
}
```

3. **Eventos NDJSON reconhecidos pelo `backend/`:**
   - `stage.progress`: avanço percentual e etapa interna (`ast_scan`, `compile_gate`, `tflocal_apply`, `twin_boot`, `http_replay`, `side_effects`, `scoring`).
   - `case.completed`: resultado resumido imediato de um caso de teste (`case_id`, `passed`, `blocking`, `duration_ms`) para atualização instantânea na UI.
   - `log.line`: linha de log já sanitizada/redigida (`source`: `legacy_app | target_app | localstack | tflocal | build`).
   - `artifact.written`: confirmação do caminho e SHA-256 do arquivo escrito atomicamente (`<path>.tmp` seguido de `os.Rename`).

4. **Tabela de Códigos de Saída (Exit Codes):**

| Código | Significado | Ação do Orquestrador (`backend/`) |
| :---: | :--- | :--- |
| `0` | Sucesso completo (Discovery concluído ou Paridade atingida) | Avança para o próximo estágio (`PROVISIONING` ou `VERIFIED`). |
| `2` | Execução concluída, mas `parity-report.json` indica falha de paridade | Lê `parity-report.json`; transita para `HEALING_PREPARE` (se houver retries) ou `FAILED`. |
| `10` | Erro de validação em `config.yaml` ou flags inválidas | Transita para `FAILED` imediatamente (sem retry de IA). |
| `11` | Erro na descoberta estática ou zero contratos encontrados | Transita para `FAILED` com diagnóstico do parser. |
| `12` | Falha de infraestrutura (`docker`, `LocalStack`, `tflocal apply`) | Se erro em `target` e `ai.heal_infra_errors: true`, tenta `HEALING_PREPARE`; senão `FAILED`. |
| `13` | Falha no *compile gate* ou *startup/healthcheck* do serviço alvo | Rota rápida para `HEALING_PREPARE` (se houver retries) sem desperdiçar tempo de replay. |
| `14` | Timeout interno excedido pelo subprocesso | Encerra grupo de processos, limpa containers por label e decide retry/fail conforme estado. |
| `1` | Erro interno inesperado / panic | Registra `stderr`, garante teardown Docker e transita para `FAILED`. |

### 4.2 Comunicação `backend/` $\leftrightarrow$ `frontend/`

- **Controle e Consultas:** REST sobre HTTP/1.1 (`http://127.0.0.1:8080/api/v1`) com payloads JSON e erros em `application/problem+json` (RFC 7807).
- **Tempo Real:** *Server-Sent Events* (SSE) em `GET /api/v1/runs/{runId}/events` com cabeçalho `Last-Event-ID` para replay contínuo direto da tabela `run_events` no SQLite (detalhado em `docs/05-api-and-control-plane.md`).

---

## 5. Banco de Estado Local Embarcado (SQLite)

### 5.1 Configuração do Motor e Migrations

- **Driver:** `modernc.org/sqlite` (Go puro, sem dependência de CGO, facilitando build estático e portabilidade).
- **Localização padrão:** `.migrationcore/state.db` (configurável em `server.sqlite_path`).
- **PRAGMAs obrigatórios na abertura da conexão:**
  ```sql
  PRAGMA journal_mode = WAL;
  PRAGMA synchronous = NORMAL;
  PRAGMA foreign_keys = ON;
  PRAGMA busy_timeout = 5000;
  PRAGMA temp_store = MEMORY;
  ```
- **Pool de conexões:** 1 conexão de escrita serializada (`SetMaxOpenConns(1)` para writer) + pool separado de leitura concorrente em WAL, eliminando `SQLITE_BUSY` sob streaming intenso de eventos.
- **Migrations:** Scripts SQL versionados (`0001_initial_schema.sql`, etc.) embarcados em `backend/internal/store/migrations` via `embed.FS` e controlados por tabela `schema_migrations`.

### 5.2 Diagrama Entidade-Relacionamento (ER)

```mermaid
erDiagram
    runs ||--o{ run_state_transitions : "registra"
    runs ||--o{ iterations : "executa"
    runs ||--o{ healing_attempts : "dispara"
    runs ||--o{ run_events : "emite"
    iterations ||--o{ test_case_results : "contem"
    healing_attempts ||--o| iterations : "gera_revalidacao"

    runs {
        TEXT id PK
        TEXT project_name
        TEXT status
        TEXT config_hash
        TEXT config_snapshot_yaml
        TEXT legacy_path
        TEXT target_path
        TEXT worktree_path
        TEXT legacy_commit_sha
        TEXT target_base_sha
        TEXT target_best_sha
        TEXT target_current_sha
        REAL best_parity_score
        REAL current_parity_score
        INTEGER current_iteration
        INTEGER max_healing_attempts
        TEXT test_plan_path
        TEXT error_code
        TEXT error_message
        TEXT created_at
        TEXT updated_at
        TEXT finished_at
    }

    run_state_transitions {
        INTEGER id PK
        TEXT run_id FK
        TEXT from_state
        TEXT to_state
        TEXT reason
        TEXT metadata_json
        TEXT created_at
    }

    iterations {
        INTEGER id PK
        TEXT run_id FK
        INTEGER iteration_number
        TEXT commit_sha
        TEXT status
        REAL parity_score
        INTEGER total_cases
        INTEGER passed_cases
        INTEGER failed_cases
        INTEGER blocking_mismatches
        TEXT dimension_scores_json
        TEXT report_path
        INTEGER duration_ms
        TEXT created_at
    }

    test_case_results {
        INTEGER id PK
        INTEGER iteration_id FK
        TEXT run_id FK
        TEXT case_id
        TEXT case_name
        TEXT method
        TEXT path
        INTEGER passed
        INTEGER blocking
        REAL case_score
        INTEGER legacy_status
        INTEGER target_status
        REAL legacy_latency_ms
        REAL target_latency_ms
        TEXT diff_summary_json
        TEXT created_at
    }

    healing_attempts {
        INTEGER id PK
        TEXT run_id FK
        INTEGER iteration_number
        INTEGER attempt_number
        TEXT provider
        TEXT model
        TEXT base_commit_sha
        TEXT resulting_commit_sha
        TEXT status
        TEXT rollback_reason
        TEXT diagnostic_path
        TEXT patch_diff_path
        TEXT files_modified_json
        INTEGER lines_added
        INTEGER lines_removed
        INTEGER duration_ms
        TEXT cli_exit_code
        TEXT created_at
        TEXT finished_at
    }

    run_events {
        INTEGER seq PK
        TEXT run_id FK
        INTEGER iteration_number
        TEXT event_type
        TEXT level
        TEXT payload_json
        TEXT created_at
    }
```

### 5.3 DDL Completo (SQLite)

```sql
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
```

### 5.4 Política de Retenção e Armazenamento

- **Artefatos completos vs. Índices:** Payloads completos de `test-plan.json`, `parity-report-iter-N.json`, `diagnostic-payload.json` e `patch-attempt-N.diff` permanecem no sistema de arquivos em `.migrationcore/runs/<run_id>/`, enquanto o SQLite guarda metadados, ponteiros de caminho e resumos consultáveis pela UI.
- **Limpeza automática configurável:** Por padrão, mantém-se os últimos 30 runs completos (`retention.max_runs: 30`); runs expirados têm seus diretórios de artefatos e worktrees removidos antes do `DELETE FROM runs` (que dispara `ON DELETE CASCADE`).
- **Prevenção de crescimento infinito de `run_events`:** Linhas brutas de `log.line` são rotacionadas ou truncadas para as últimas 5.000 linhas por run após a conclusão do run, preservando integralmente eventos estruturais (`run.state_changed`, `iteration.scored`, `healing.*`, `run.finished`).
