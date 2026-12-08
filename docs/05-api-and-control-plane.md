# 05 — API do Control Plane (REST + SSE) e Wireframes da UI

> **Escopo:** Este documento especifica o contrato HTTP/REST (`/api/v1`) e o protocolo *Server-Sent Events* (SSE) expostos por `backend/` (`mc-server` em `127.0.0.1:8080`), além da arquitetura de rotas, gerenciamento de stream e wireframes estruturais do Control Plane em `frontend/` (Next.js App Router em `http://localhost:3000`).

---

## 1. Contrato Padrão de Erros (RFC 7807)

Todas as respostas `4xx` e `5xx` da API retornam `Content-Type: application/problem+json`:

```json
{
  "type": "https://migrationcore.local/problems/run-already-active",
  "title": "Active migration run already exists",
  "status": 409,
  "detail": "Run 0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b is currently in state VALIDATING for project orders-service-migration",
  "instance": "/api/v1/runs",
  "error_code": "RUN_CONFLICT"
}
```

---

## 2. Catálogo Completo de Endpoints REST (`/api/v1`)

### 2.1 `GET /api/v1/health`
Verifica vitalidade do `mc-server` e acesso ao SQLite.
* **Respostas:** `200 OK`
```json
{
  "status": "ok",
  "version": "0.1.0",
  "sqlite": "connected",
  "uptime_seconds": 142
}
```

### 2.2 `GET /api/v1/preflight`
Executa checagens não destrutivas de ambiente (Docker Daemon, `tflocal`/`terraform`, `git`, `mc-worker`, `mc-validator`, diretórios do projeto e CLI de IA selecionada).
* **Respostas:** `200 OK` (mesmo se algum check falhar, reporta `ready: false` com diagnóstico acionável)
```json
{
  "ready": true,
  "checked_at": "2026-12-07T21:15:00Z",
  "checks": [
    { "name": "docker_daemon", "ok": true, "version": "27.3.1", "detail": "Docker socket reachable" },
    { "name": "tflocal", "ok": true, "version": "1.9.8", "detail": "tflocal and terraform binaries found" },
    { "name": "git_repos", "ok": true, "version": "2.47.0", "detail": "legacy readable, target git clean" },
    { "name": "ai_cli", "ok": true, "provider": "claude-code", "version": "2.1.12", "detail": "claude binary ready" }
  ]
}
```

### 2.3 `GET /api/v1/config` e `PUT /api/v1/config`
Lê a configuração parseada e o YAML bruto atual, ou valida e atualiza `config.yaml` atomicamente.
* **Query (`GET`):** nenhuma.
* **Request (`PUT`):**
```json
{
  "raw_yaml": "schema_version: \"1.0\"\nproject:\n  name: \"orders-service-migration\"\n"
}
```
* **Response (`200 OK`):**
```json
{
  "config_hash": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "raw_yaml": "schema_version: \"1.0\"\n...",
  "parsed": {
    "project_name": "orders-service-migration",
    "ai_provider": "claude-code",
    "ai_model": "sonnet",
    "min_parity_score": 98.0,
    "max_healing_attempts": 3
  }
}
```
* **Erros (`PUT`):** `400 Bad Request` (`INVALID_CONFIG_YAML` com linha/campo inválido), `409 Conflict` se houver run ativo.

### 2.4 `POST /api/v1/runs`
Cria e inicia assincronamente uma nova execução da máquina de estados.
* **Request:**
```json
{
  "trigger": "ui",
  "override_max_healing_attempts": 3
}
```
* **Response (`201 Created`):**
```json
{
  "id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "project_name": "orders-service-migration",
  "status": "PREFLIGHT",
  "current_iteration": 0,
  "best_parity_score": 0.0,
  "max_healing_attempts": 3,
  "created_at": "2026-12-07T21:16:00Z"
}
```
* **Erros:** `409 Conflict` (já existe run ativo), `422 Unprocessable Entity` (configuração inválida).

### 2.5 `GET /api/v1/runs`
Lista runs ordenados do mais recente para o mais antigo com paginação por cursor/offset.
* **Query Params:** `status` (opcional), `limit` (default `20`, max `100`), `offset` (default `0`).
* **Response (`200 OK`):**
```json
{
  "items": [
    {
      "id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
      "project_name": "orders-service-migration",
      "status": "VERIFIED",
      "current_iteration": 2,
      "best_parity_score": 99.4,
      "current_parity_score": 99.4,
      "max_healing_attempts": 3,
      "created_at": "2026-12-07T21:16:00Z",
      "finished_at": "2026-12-07T21:19:45Z"
    }
  ],
  "total": 1,
  "limit": 20,
  "offset": 0
}
```

### 2.6 `GET /api/v1/runs/{runId}`
Retorna visão consolidada do run, histórico de transições de estado e resumo de todas as iterações.
* **Response (`200 OK`):**
```json
{
  "id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "project_name": "orders-service-migration",
  "status": "VERIFIED",
  "legacy_commit_sha": "a1b2c3d4e5f60011223344556677889900aabbcc",
  "target_base_sha": "11223344556677889900aabbccddeeff00112233",
  "target_best_sha": "99887766554433221100ffeeddccbbaa99887766",
  "best_parity_score": 99.4,
  "current_parity_score": 99.4,
  "current_iteration": 2,
  "max_healing_attempts": 3,
  "transitions": [
    { "from_state": "IDLE", "to_state": "PREFLIGHT", "reason": "run_started", "created_at": "2026-12-07T21:16:00Z" },
    { "from_state": "PREFLIGHT", "to_state": "DISCOVERING", "reason": "preflight_passed", "created_at": "2026-12-07T21:16:03Z" }
  ],
  "iterations": [
    {
      "iteration_number": 1,
      "commit_sha": "11223344556677889900aabbccddeeff00112233",
      "status": "FAILED",
      "parity_score": 68.42,
      "passed_cases": 1,
      "failed_cases": 1,
      "blocking_mismatches": 2,
      "duration_ms": 28410
    },
    {
      "iteration_number": 2,
      "commit_sha": "99887766554433221100ffeeddccbbaa99887766",
      "status": "PASSED",
      "parity_score": 99.4,
      "passed_cases": 2,
      "failed_cases": 0,
      "blocking_mismatches": 0,
      "duration_ms": 24105
    }
  ]
}
```
* **Erros:** `404 Not Found` se `runId` não existir.

### 2.7 `POST /api/v1/runs/{runId}/cancel`
Solicita cancelamento imediato de um run não terminal (`SIGKILL` no grupo de processos e teardown Docker).
* **Response (`202 Accepted`):**
```json
{
  "id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "status": "CANCELLED",
  "message": "Cancellation signal dispatched to orchestrator"
}
```

### 2.8 `GET /api/v1/runs/{runId}/plan`
Retorna o conteúdo completo de `test-plan.json` gerado pelo `mc-worker`.
* **Response (`200 OK`):** JSON conforme schema de `test-plan.json` (`docs/03-data-contracts.md`).
* **Erros:** `404 Not Found` se o run não existir ou ainda não tiver concluído `DISCOVERING`.

### 2.9 `GET /api/v1/runs/{runId}/iterations/{iteration}/report`
Retorna o relatório completo `parity-report-iter-N.json`, com suporte a filtro opcional para o *Diff Inspector*.
* **Query Params:** `only_failed` (`true|false`), `case_id` (opcional).
* **Response (`200 OK`):** JSON conforme schema de `parity-report.json` (`docs/03-data-contracts.md`).

### 2.10 `GET /api/v1/runs/{runId}/healing`
Retorna a timeline de tentativas de *Self-Healing*, incluindo metadados, estatísticas de diff e o conteúdo textual dos patches gerados em cada tentativa.
* **Response (`200 OK`):**
```json
{
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "attempts": [
    {
      "attempt_number": 1,
      "iteration_number": 1,
      "provider": "claude-code",
      "model": "sonnet",
      "base_commit_sha": "11223344556677889900aabbccddeeff00112233",
      "resulting_commit_sha": "99887766554433221100ffeeddccbbaa99887766",
      "status": "APPLIED",
      "rollback_reason": null,
      "files_modified": ["internal/orders/handler.go", "internal/orders/sqs_publisher.go"],
      "lines_added": 14,
      "lines_removed": 4,
      "duration_ms": 34200,
      "patch_diff": "diff --git a/internal/orders/handler.go b/internal/orders/handler.go\n..."
    }
  ]
}
```

### 2.11 `POST /api/v1/runs/{runId}/export-patch`
Exporta a diferença entre `target_base_sha` e `target_best_sha` da worktree isolada para o usuário revisar ou aplicar no repositório principal.
* **Request (`mode: "download_patch"` ou `"create_branch"`):**
```json
{
  "mode": "create_branch",
  "branch_name": "migrationcore/orders-parity-fix"
}
```
* **Response (`200 OK` para `create_branch`):**
```json
{
  "mode": "create_branch",
  "branch_name": "migrationcore/orders-parity-fix",
  "base_commit_sha": "11223344556677889900aabbccddeeff00112233",
  "exported_commit_sha": "99887766554433221100ffeeddccbbaa99887766",
  "files_changed": 2
}
```
* **Response (`200 OK` para `download_patch`):** `Content-Type: text/x-diff; charset=utf-8` com o patch unificado gerado por `git diff`.

---

## 3. Protocolo de Streaming SSE (`GET /api/v1/runs/{runId}/events`)

### 3.1 Semântica de Conexão, Replay e Keepalive

* **Headers de Resposta:**
  - `Content-Type: text/event-stream`
  - `Cache-Control: no-cache`
  - `Connection: keep-alive`
  - `X-Accel-Buffering: no`
* **Replay via `Last-Event-ID`:**
  - Cada evento emitido possui `id: <seq>` correspondente a `run_events.seq` (inteiro monotônico no SQLite).
  - Se o navegador reconectar enviando o header `Last-Event-ID: 142` (ou query param `?after_seq=142`), o servidor primeiro consulta `SELECT ... FROM run_events WHERE run_id = ? AND seq > 142 ORDER BY seq ASC` e envia todos os eventos perdidos antes de assinar o canal em memória para eventos ao vivo.
* **Keepalive:** A cada **15 segundos** sem eventos, o servidor envia o comentário `: ping\n\n` para evitar timeout de proxies/navegadores.
* **Encerramento:** Após emitir `run.finished`, o servidor encerra o stream SSE de forma limpa se o run estiver em estado terminal (`VERIFIED`, `FAILED`, `CANCELLED`).

### 3.2 Catálogo Completo de Eventos SSE

1. `run.state_changed`
```json
{
  "seq": 12,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "from_state": "PROVISIONING",
  "to_state": "VALIDATING",
  "reason": "twins_healthy",
  "ts": "2026-12-07T21:17:02Z"
}
```
2. `stage.progress`
```json
{
  "seq": 13,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "stage": "http_replay",
  "message": "Executing differential test case TC-001 (1/2)",
  "percent": 50,
  "ts": "2026-12-07T21:17:05Z"
}
```
3. `log.line`
```json
{
  "seq": 14,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "source": "target_app",
  "level": "warn",
  "line": "[WARN] sqs publish failed: MissingRequiredAttribute event_type; sent to DLQ",
  "ts": "2026-12-07T21:17:06Z"
}
```
4. `case.completed`
```json
{
  "seq": 15,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "case_id": "TC-001",
  "case_name": "Create order with two items emits SQS event, S3 invoice and DynamoDB audit",
  "passed": false,
  "blocking": true,
  "case_score": 68.42,
  "duration_ms": 480,
  "ts": "2026-12-07T21:17:07Z"
}
```
5. `iteration.scored`
```json
{
  "seq": 18,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "parity_score": 68.42,
  "best_parity_score": 68.42,
  "passed": false,
  "blocking_mismatches": 2,
  "ts": "2026-12-07T21:17:28Z"
}
```
6. `healing.started`
```json
{
  "seq": 21,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "attempt_number": 1,
  "provider": "claude-code",
  "model": "sonnet",
  "target_failures": ["TC-001"],
  "ts": "2026-12-07T21:17:31Z"
}
```
7. `healing.output`
```json
{
  "seq": 22,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "attempt_number": 1,
  "stream": "stdout",
  "line": "Patching internal/orders/sqs_publisher.go to include event_type attribute",
  "ts": "2026-12-07T21:17:48Z"
}
```
8. `healing.completed`
```json
{
  "seq": 25,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "iteration": 1,
  "attempt_number": 1,
  "status": "APPLIED",
  "files_modified": ["internal/orders/handler.go", "internal/orders/sqs_publisher.go"],
  "lines_added": 14,
  "lines_removed": 4,
  "rollback_reason": null,
  "ts": "2026-12-07T21:18:05Z"
}
```
9. `run.finished`
```json
{
  "seq": 40,
  "run_id": "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b",
  "final_status": "VERIFIED",
  "best_parity_score": 99.4,
  "total_iterations": 2,
  "total_healing_attempts": 1,
  "duration_ms": 225000,
  "ts": "2026-12-07T21:19:45Z"
}
```

---

## 4. Arquitetura do Control Plane (`frontend/`) e Wireframes

### 4.1 Mapa de Rotas Next.js App Router

* `/` — **Dashboard de Runs & Preflight**: status do ambiente local, botão de novo run, configuração rápida do `config.yaml` e tabela histórica de execuções.
* `/runs/[runId]` — **Parity Score Breakdown**: barra de progresso da máquina de estados ao vivo, score global, cards das 6 dimensões, lista de casos de teste com filtros e console de logs SSE.
* `/runs/[runId]/cases/[caseId]` — **Diff Inspector Lado a Lado**: comparação sincronizada Legado vs. Alvo para HTTP (status, headers, JSON normalizado), PostgreSQL, SQS/DLQ, S3 e DynamoDB.
* `/runs/[runId]/healing` — **Timeline de Self-Healing**: linha do tempo das tentativas BYO-CLI, diffs aplicados/revertidos, motivos de rollback e ação de exportação final (`Export Patch` / `Create Branch`).

### 4.2 Wireframes Estruturais

#### Tela 1: Dashboard de Runs (`/`)

```text
+----------------------------------------------------------------------------------+
| MigrationCore  [orders-service-migration]        Preflight: [OK Docker/CLI]      |
+----------------------------------------------------------------------------------+
| Ambiente Local                                                                   |
|  Legacy: ./examples/orders-legacy (java/spring)                                  |
|  Target: ./examples/orders-target (go/chi)     BYO-CLI: claude-code (sonnet)     |
|  [ Editar config.yaml ]   [ Revalidar Preflight ]       [ > Run Parity Check ]   |
+----------------------------------------------------------------------------------+
| Execucoes Recentes                                           Filtro: [Todos v]   |
+------------+--------------+----------+-----------+----------+--------------------+
| Run ID     | Status       | Iteracao | Parity    | Healing  | Acoes              |
+------------+--------------+----------+-----------+----------+--------------------+
| 0194f1a2.. | [VERIFIED]   | 2        |  99.4%    | 1/3 ok   | [Abrir] [Exportar] |
| 0194ef01.. | [FAILED]     | 4        |  71.0%    | 3/3 max  | [Abrir]            |
| 0194ea10.. | [CANCELLED]  | 1        |  45.2%    | 0/3      | [Abrir]            |
+------------+--------------+----------+-----------+----------+--------------------+
```

#### Tela 2: Parity Score Breakdown (`/runs/[runId]`)

```text
+----------------------------------------------------------------------------------+
| <- Runs  Run 0194f1a2..  Status: [VALIDATING -> EVALUATING]    [ Abortar Run ]   |
+----------------------------------------------------------------------------------+
| Pipeline: (x) Preflight -> (x) Discover -> (x) Twin+tflocal -> (*) Validate      |
|           -> ( ) Evaluate -> ( ) Self-Heal -> ( ) Verified                       |
+------------------------------------+---------------------------------------------+
| PARITY SCORE GLOBAL                | DIMENSOES ATIVAS (Meta: >= 98.0%)           |
|                                    |  HTTP Contract (40%)   [#####-----]  50.0%  |
|          68.42 %                   |  PostgreSQL    (25%)   [##########] 100.0%  |
|   Melhor ate agora: 68.42%         |  SQS / DLQ     (15%)   [#####-----]  50.0%  |
|   Bloqueantes: 2                   |  S3 Objects    (10%)   [##########] 100.0%  |
|   Iteracao: 1 | Healing: 0/3       |  DynamoDB       (5%)   [##########] 100.0%  |
|                                    |  Latency p95    (5%)   [##--------]  18.4%  |
+------------------------------------+---------------------------------------------+
| Casos de Teste (test-plan.json)      [x] Somente Falhas   [ Ver Timeline Heal ]  |
+--------+-----------------------------------+---------+--------+------------------+
| ID     | Caso                              | HTTP    | SideFX | Score / Acao     |
+--------+-----------------------------------+---------+--------+------------------+
| TC-001 | POST /v1/orders (2 itens)         | MISMATCH| SQS DLQ| 68.4% [Ver Diff] |
| TC-002 | POST /v1/orders (vazio -> 422)    | MATCH   | OK     | 100%  [Ver Diff] |
+--------+-----------------------------------+---------+--------+------------------+
| Live Stream (SSE /events)          [Filter: All | target_app | localstack | cli] |
| 21:17:05 [validator] Executing differential test case TC-001 (1/2)               |
| 21:17:06 [target_app] WARN sqs publish failed: MissingRequiredAttribute          |
+----------------------------------------------------------------------------------+
```

#### Tela 3: Diff Inspector Lado a Lado (`/runs/[runId]/cases/[caseId]`)

```text
+----------------------------------------------------------------------------------+
| <- Breakdown   Caso TC-001: POST /v1/orders    [BLOQUEANTE]    Score: 68.42%     |
+----------------------------------------------------------------------------------+
| Tabs: [ HTTP Payload & Headers ]  [ PostgreSQL ]  [ SQS / DLQ ]  [ S3 ]  [ DDB ] |
+----------------------------------------+-----------------------------------------+
| LEGACY (Java / Spring Boot) - 201      | TARGET (Go / Chi) - 201                 |
| Latencia: 18.4 ms                      | Latencia: 11.2 ms                       |
+----------------------------------------+-----------------------------------------+
| {                                      | {                                       |
|   "order_id": "<UUID>",  (normalizado) |   "order_id": "<UUID>",  (normalizado)  |
| - "status": "CONFIRMED",               | + "status": "PENDING",                  |
|   "total_amount": 109.8,               |   "total_amount": 109.8,                |
|   "currency": "BRL"                    |   "currency": "BRL"                     |
| }                                      | }                                       |
+----------------------------------------+-----------------------------------------+
| Side-Effects Divergentes (Aba SQS/DLQ):                                          |
|  Fila orders-created: Legacy=1 msg | Target=0 msg (1 msg desviada p/ DLQ)        |
|  Motivo: MissingRequiredAttribute event_type                                     |
+----------------------------------------------------------------------------------+
```

#### Tela 4: Timeline de Self-Healing (`/runs/[runId]/healing`)

```text
+----------------------------------------------------------------------------------+
| <- Breakdown   Self-Healing Timeline (Run 0194f1a2..)   [ Exportar Patch / PR ]  |
+----------------------------------------------------------------------------------+
| Iteracao 1 (Base: 11223344) -> Score: 68.42% (2 bloqueantes)                     |
|   |                                                                              |
|   +-- Attempt #1 [APPLIED] | Provider: claude-code (sonnet) | 34.2s              |
|       Arquivos: internal/orders/handler.go, internal/orders/sqs_publisher.go     |
|       Diff: +14 / -4 linhas   | Commit: 99887766                                 |
|       [ Ver Diagnostic Payload ]  [ Expandir Git Diff ]  [ Ver Logs CLI ]        |
|   |                                                                              |
| Iteracao 2 (Commit: 99887766) -> Score: 99.40% (0 bloqueantes) [VERIFIED]        |
+----------------------------------------------------------------------------------+
| Acao Final Disponivel:                                                           |
|  (o) Criar branch no repo alvo: [ migrationcore/orders-parity-fix ]              |
|  ( ) Baixar arquivo .patch unificado                                             |
|                                                       [ Confirmar Exportacao ]   |
+----------------------------------------------------------------------------------+
```
