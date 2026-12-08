# 07 — Plano de Implementação em Vertical Slices

> **Escopo:** Este plano divide a construção do **MigrationCore** em **6 fases verticais** entregáveis e verificáveis de forma independente. Cada fase entrega valor funcional ponta a ponta e só avança após cumprir seus critérios de aceite e estratégia de testes.

---

## 1. Mapa de Dependências entre Fases

```mermaid
flowchart LR
    F0["Fase 0: Fundacao, Config e Examples"] --> F1["Fase 1: Vertical Slice 1 (HTTP + Postgres Twin)"]
    F1 --> F2["Fase 2: Vertical Slice 2 (LocalStack + tflocal + Side-Effects)"]
    F2 --> F3["Fase 3: Vertical Slice 3 (BYO-CLI Self-Healing + Sandboxing)"]
    F1 --> F4["Fase 4: Vertical Slice 4 (REST API + SSE + Control Plane UI)"]
    F3 --> F4
    F4 --> F5["Fase 5: Hardening (AST Tree-Sitter, Load p95 e E2E)"]
```

---

## 2. Fases de Implementação

### Fase 0 — Fundação do Monorepo, `config.yaml`, SQLite e *Golden Path* de Exemplo

* **Objetivo:** Estabelecer os módulos Go, os pacotes compartilhados de contrato, o banco SQLite com migrations e um par real de microsserviços de exemplo (`orders-legacy` vs. `orders-target`) com divergências intencionais para validar todas as fases seguintes.
* **Entregáveis Exatos:**
  - `go.work` unificando `backend/go.mod`, `workers/go.mod` e `validations/go.mod` (e módulo de contratos compartilhados se aplicável, ou schemas replicados/importados).
  - `config.yaml` padrão na raiz e `.gitignore` completo (Go, Node/Next.js, Terraform, `.migrationcore/`).
  - `backend/internal/config/` (parser e validador completo de `config.yaml`).
  - `backend/internal/store/` + `backend/internal/store/migrations/0001_initial_schema.sql` com as 6 tabelas (`runs`, `run_state_transitions`, `iterations`, `test_case_results`, `healing_attempts`, `run_events`).
  - `examples/orders-legacy/` (API mínima containerizada + Postgres migrations + `openapi.yaml`).
  - `examples/orders-target/` (API Go + Postgres migrations + Terraform `infra/terraform/` + 2 bugs controlados: payload `status: "PENDING"` em vez de `"CONFIRMED"` e falta de atributo no SQS causando envio para DLQ).
- **Critérios de Aceite:**
  1. `go test ./...` passa em todos os módulos iniciais.
  2. `backend` abre `.migrationcore/state.db` em modo `WAL`, aplica `0001_initial_schema.sql` e valida `examples` via `config.yaml`.
  3. `docker build` de `examples/orders-legacy` e `examples/orders-target` conclui com código `0`.
- **Estratégia de Testes:**
  - *Unit:* Testes do validador de `config.yaml` (rejeição de pesos != 1.0, metacaracteres de shell em comandos, portas inválidas) e testes de CRUD + constraints `CHECK` no SQLite em `:memory:`.
- **Riscos e Dependências:** Garantir que `examples/orders-legacy` seja leve para subir rápido durante testes de desenvolvimento.

---

### Fase 1 — Vertical Slice 1: Máquina de Estados + Discovery OpenAPI + Twin HTTP & PostgreSQL

* **Objetivo:** Executar o primeiro pipeline completo sem IA e sem LocalStack ainda: descobrir rotas via OpenAPI, subir ambos os serviços com PostgreSQL em redes Docker `internal: true`, executar replay HTTP diferencial com normalização e emitir `parity-report.json`.
* **Entregáveis Exatos:**
  - `workers/cmd/mc-worker/` e `workers/internal/parser/{openapi,sql}/` + `workers/internal/planner/` gerando `test-plan.json` atômico e stream NDJSON.
  - `validations/cmd/mc-validator/` e `validations/internal/{gate,twin,replay,probes,normalizer,scorer}/`:
    - *Compile gate* no alvo.
    - Criação das redes `mc-<run_id>-legacy` e `mc-<run_id>-target` (`Internal: true`).
    - Containers PostgreSQL independentes + seed SQL + reset entre casos.
    - Probes de diff de tabelas PostgreSQL e comparador JSON com pipeline de normalização completo (`docs/03-data-contracts.md`).
  - `backend/internal/orchestrator/` (estados `IDLE` $\to$ `PREFLIGHT` $\to$ `DISCOVERING` $\to$ `PROVISIONING` $\to$ `VALIDATING` $\to$ `EVALUATING` $\to$ `VERIFIED`/`FAILED`/`CANCELLED`) e `backend/internal/runner/`.
- **Critérios de Aceite:**
  1. Rodar o orquestrador sobre `examples/` produz `test-plan.json` e `parity-report-iter-1.json` válidos contra os JSON Schemas da especificação.
  2. Campo `order_id` (UUID) e `created_at` são normalizados sem gerar falso positivo; divergência em `$.status` (`CONFIRMED` vs. `PENDING`) é detectada e registrada no SQLite.
  3. Após término ou `SIGINT`, zero containers ou redes `mc.run_id` permanecem ativos no Docker.
- **Estratégia de Testes:**
  - *Unit:* Suite extensiva do `normalizer` (JSONPath, regex, arrays não ordenados, `float_epsilon`, `timestamp_tolerance_ms`) e `scorer` (renormalização de pesos).
  - *Integration:* Teste com `testcontainers-go` subindo o par `examples/` e validando detecção exata da divergência HTTP + PostgreSQL e limpeza de redes após o run.
- **Riscos e Dependências:** Tempo de boot dos containers em máquinas com menos RAM; mitigar com imagens Alpine e healthcheck rápido.

---

### Fase 2 — Vertical Slice 2: Infraestrutura AWS Efêmera (LocalStack + `tflocal`) e Side-Effects Cloud

* **Objetivo:** Integrar LocalStack Community e `tflocal` ao ambiente *twin* do alvo, ativando probes de efeitos colaterais em **SQS/DLQ**, **S3** e **DynamoDB** e o cálculo completo do *Parity Score* ponderado nas 6 dimensões.
* **Entregáveis Exatos:**
  - `validations/internal/tflocal/` (boot do LocalStack Community `sqs,s3,dynamodb`, `tflocal init`/`apply`, extração de outputs para env vars de `target-app`).
  - Extensão de `validations/internal/probes/` com inspetores de SQS (mensagens na fila principal + captura de desvios na DLQ), S3 (listagem, tamanho, `Content-Type` e SHA-256 de objetos) e DynamoDB (itens por tabela).
  - `workers/internal/parser/iac/` lendo arquivos `.tf` para incluir recursos AWS descobertos no `test-plan.json`.
  - Atualização de `examples/orders-target/infra/terraform/` com fila SQS, DLQ, bucket S3 e tabela DynamoDB.
- **Critérios de Aceite:**
  1. `tflocal apply` cria automaticamente fila, DLQ, bucket e tabela dentro do LocalStack efêmero da rede `mc-<run_id>-target`.
  2. O caso `TC-001` detecta simultaneamente a divergência JSON (`$.status`) e o desvio de mensagem para a `orders-created-dlq`, atribuindo score composto conforme os pesos configurados.
  3. Credenciais AWS injetadas nos containers são estritamente dummy (`test`/`test`) e nunca vazam para fora da rede `internal: true`.
- **Estratégia de Testes:**
  - *Unit:* Parser de outputs do `tflocal` e comparadores de estado SQS/S3/DynamoDB com fixtures JSON.
  - *Integration:* Execução real contra LocalStack efêmero validando publicação, consumo/DLQ, upload S3 e gravação DynamoDB, além de teste negativo confirmando bloqueio de egress externo na rede Docker.
- **Riscos e Dependências:** `tflocal` e `terraform` precisam estar documentados no preflight check (`GET /api/v1/preflight`) com mensagem clara caso ausentes no host.

---

### Fase 3 — Vertical Slice 3: Loop de *Self-Healing* via BYO-CLI e Sandboxing Completo

* **Objetivo:** Fechar o ciclo autônomo de autocorreção: isolar o repositório alvo em `git worktree`, sanitizar segredos, gerar `diagnostic-payload.json`, invocar a CLI de IA local em modo headless, aplicar o guardião de paths/symlinks, revalidar e executar rollback automático em caso de regressão ou violação.
* **Entregáveis Exatos:**
  - `backend/internal/security/` (motor de redação de segredos `.env`, JWT, AWS keys, connection strings e heurística de entropia de Shannon).
  - `backend/internal/worktree/` (criação/reset/clean de `git worktree`, guardião de `allowed_paths`/`forbidden_paths`, resolução de symlinks `EvalSymlinks`, circuit breaker `max_files_modified`/`max_diff_lines` e gerador de patch/branch).
  - `backend/internal/agent/` (interface `AgentRunner` + adaptadores `claude-code`, `antigravity`, `gemini-cli`, `codex`, `custom` + construtor de `diagnostic-payload.json` + histórico `previous_attempts`).
  - Integração completa dos estados `HEALING_PREPARE`, `HEALING_RUNNING` e `ROLLING_BACK` no `orchestrator`.
- **Critérios de Aceite:**
  1. Em teste E2E com adaptador simulado (script CLI mock determinístico em `custom`) ou CLI real em `examples/orders-target`, o sistema parte do score ~68% (Iteração 1), aplica o patch na worktree, revalida (Iteração 2) e atinge `VERIFIED` ($\ge 98\%$, 0 bloqueantes).
  2. Se a CLI tentar editar `config.yaml`, criar symlink externo ou causar queda no *Parity Score*, o sistema executa `ROLLING_BACK` e restaura `target_best_sha` preservando `best_parity_score`.
  3. Nenhum token `.env` ou JWT de fixture aparece em `diagnostic-payload.json` ou `run_events`.
- **Estratégia de Testes:**
  - *Unit:* Suite de segurança (`internal/security` e `internal/worktree`) testando todos os vetores da tabela STRIDE (`docs/04-security-and-sandboxing.md`), mais testes de timeout com `Setpgid`/`SIGKILL`.
  - *Integration:* Cenário completo usando `ai.provider: "custom"` com script determinístico que: (a) viola `forbidden_paths` $\to$ rollback; (b) introduz regressão $\to$ rollback; (c) corrige os dois bugs $\to$ `VERIFIED`.
- **Riscos e Dependências:** Variação de flags entre versões das CLIs reais; mitigado mantendo o modo `custom` como baseline determinístico nos testes automatizados e testes manuais/smoke com as CLIs instaladas.

---

### Fase 4 — Vertical Slice 4: API REST, Streaming SSE e Control Plane Web (`frontend/`)

* **Objetivo:** Expor toda a observabilidade e controle operacional através da API `/api/v1` (REST + SSE com replay) e da interface web em Next.js com as 4 telas especificadas.
* **Entregáveis Exatos:**
  - `backend/internal/api/` (todos os 11 endpoints `/api/v1/*`, respostas RFC 7807, broker SSE conectado a `run_events` com `Last-Event-ID` e keepalive 15s).
  - `frontend/` (Next.js App Router + TypeScript + Tailwind):
    - `/` (Dashboard de Runs, Preflight Status e editor/visualizador de `config.yaml`).
    - `/runs/[runId]` (Pipeline stepper em tempo real, Parity Score gauge, breakdown das 6 dimensões, console de logs SSE).
    - `/runs/[runId]/cases/[caseId]` (Diff Inspector lado a lado HTTP, PostgreSQL, SQS/DLQ, S3 e DynamoDB com destaque de campos normalizados).
    - `/runs/[runId]/healing` (Timeline de Self-Healing, diffs por tentativa e fluxo de `Export Patch` / `Create Branch`).
- **Critérios de Aceite:**
  1. Ao iniciar um run pela UI, todas as transições de estado, logs e resultados de casos aparecem em tempo real sem refresh manual.
  2. Recarregar a página no meio do run (F5) reconecta o `EventSource` com `Last-Event-ID` e reconstrói a timeline sem perda nem duplicação de eventos.
  3. Botão `Exportar Patch / Criar Branch` gera `.patch` baixável ou cria a branch dedicada no repositório alvo sem modificar `main`.
- **Estratégia de Testes:**
  - *Backend:* `httptest` para todos os endpoints REST, validação RFC 7807 e teste de replay SSE reconectando a partir de `Last-Event-ID`.
  - *Frontend:* Testes de componentes e hook `useRunStream` (Vitest/Testing Library) + verificação E2E com Playwright contra `mc-server` real (Dashboard $\to$ Start Run $\to$ Diff Inspector $\to$ Export).
- **Riscos e Dependências:** Manter contrato TypeScript de `frontend/src/lib/api.ts` 100% sincronizado com os structs JSON de `backend/`.

---

### Fase 5 — Hardening: Parsers AST `tree-sitter`, Load Testing (`p95`/`p99`) e Suite E2E

* **Objetivo:** Expandir a descoberta estática para repositórios que não possuem OpenAPI completo, implementar os cenários de carga concorrente (`load_scenarios`) e endurecer o projeto para distribuição e demonstração pública.
* **Entregáveis Exatos:**
  - `workers/internal/parser/treesitter/` com extratores AST reais para **Go** (`net/http`, `chi`, `gin`), **Java** (`Spring Boot @RestController/@RequestMapping`) e **TypeScript** (`Express`/`Fastify`), além de detecção de env vars e chamadas AWS SDK.
  - `validations/internal/replay/load.go` executando `load_scenarios` contra ambos os twins e computando `p50`, `p95`, `p99` e `error_rate` para a dimensão `latency`.
  - Política de retenção automática de runs antigos (`retention_max_runs`) e varredura de containers órfãos na inicialização do `mc-server`.
  - Documentação operacional final de demo reproduzível (`make demo` ou comando único subindo backend + frontend contra `examples/`).
- **Critérios de Aceite:**
  1. `mc-worker discover` extrai rotas e DTOs de um serviço Spring Boot e de um serviço Go mesmo com `openapi_path` vazio.
  2. `load_scenarios` detecta degradação artificial de latência acima de `max_p95_regression_pct` e reflete corretamente na dimensão `latency`.
  3. Suite completa (unit + integration + E2E) executa limpa em CI/local sem deixar processos, worktrees ou recursos Docker órfãos.
- **Estratégia de Testes:**
  - *Unit:* Fixtures de código-fonte Java, Go e TypeScript para `tree-sitter`.
  - *E2E:* Execução completa do fluxo Golden Path de ponta a ponta (do `POST /api/v1/runs` até `VERIFIED` e `export-patch`) com verificação de zero vazamento de recursos no `docker system df`.

---

## 3. Definition of Done (DoD) Global por Entrega

Nenhuma fase ou PR é considerada concluída sem atender a todos os itens abaixo:
- [ ] Contratos de dados (`config.yaml`, `test-plan.json`, `parity-report.json`, `diagnostic-payload.json`) e APIs seguem exatamente `docs/03-data-contracts.md` e `docs/05-api-and-control-plane.md`.
- [ ] Todos os testes unitários e de integração da fase executam e passam sem skips injustificados.
- [ ] Verificação de limpeza: nenhum container, rede Docker ou `git worktree` temporário permanece após o término dos testes.
- [ ] Logs e payloads enviados para CLI/SSE passam obrigatoriamente pelo redator de segredos (`internal/security`).
- [ ] Código em Go formatado (`gofmt`) e validado (`go vet ./...`); código TypeScript sem erros de tipagem (`tsc --noEmit`).
