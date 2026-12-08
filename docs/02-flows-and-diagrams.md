# 02 — Fluxos Críticos, Máquina de Estados e Topologia Efêmera

> **Escopo:** Este documento modela todos os fluxos de execução do **MigrationCore** em nível determinístico: a máquina de estados de 12 estados, a topologia de rede e containers dos ambientes *twin* (Legado vs. Alvo + LocalStack), o fluxo de validação em camadas (*fail-fast*) e o ciclo completo de *Self-Healing* com rollback automático em `git worktree`.

---

## 1. Máquina de Estados de Uma Execução

### 1.1 Diagrama de Estados (`stateDiagram-v2`)

```mermaid
stateDiagram-v2
    [*] --> IDLE : Run criado (POST /api/v1/runs)

    IDLE --> PREFLIGHT : Inicia orquestracao
    PREFLIGHT --> DISCOVERING : Docker, git, CLI e paths validos
    PREFLIGHT --> FAILED : Erro de preflight ou config

    DISCOVERING --> PROVISIONING : test-plan.json gerado (exit 0)
    DISCOVERING --> FAILED : Falha AST/OpenAPI ou zero contratos

    PROVISIONING --> VALIDATING : Compile gate, tflocal e twins saudaveis
    PROVISIONING --> HEALING_PREPARE : Erro build/infra no target e heal_infra_errors=true
    PROVISIONING --> FAILED : Erro legado, infra global ou retries esgotados

    VALIDATING --> EVALUATING : parity-report.json gerado (exit 0 ou 2)
    VALIDATING --> FAILED : Erro interno ou timeout critico

    EVALUATING --> VERIFIED : score >= min_score e blocking_mismatches == 0
    EVALUATING --> ROLLING_BACK : Iteracao > 0 e score < best_parity_score (regressao)
    EVALUATING --> HEALING_PREPARE : Falha sem regressao e attempts < max_healing_attempts
    EVALUATING --> FAILED : Attempts esgotados sem atingir paridade

    HEALING_PREPARE --> HEALING_RUNNING : Worktree isolada e diagnostic-payload.json prontos
    HEALING_PREPARE --> FAILED : Erro ao criar worktree ou extrair diagnostico

    HEALING_RUNNING --> PROVISIONING : Patch aplicado e aprovado no guardiao de paths
    HEALING_RUNNING --> ROLLING_BACK : Violacao de politica, timeout CLI ou zero mudancas

    ROLLING_BACK --> HEALING_PREPARE : Reset para target_best_sha e attempts < max_healing_attempts
    ROLLING_BACK --> FAILED : Reset para target_best_sha e attempts esgotados

    PREFLIGHT --> CANCELLED : Cancelamento solicitado
    DISCOVERING --> CANCELLED : Cancelamento solicitado
    PROVISIONING --> CANCELLED : Cancelamento solicitado
    VALIDATING --> CANCELLED : Cancelamento solicitado
    EVALUATING --> CANCELLED : Cancelamento solicitado
    HEALING_PREPARE --> CANCELLED : Cancelamento solicitado
    HEALING_RUNNING --> CANCELLED : Cancelamento solicitado
    ROLLING_BACK --> CANCELLED : Cancelamento solicitado

    VERIFIED --> [*]
    FAILED --> [*]
    CANCELLED --> [*]
```

### 1.2 Especificação por Estado

| Estado | Timeout Padrão | Ações de Entrada e Processamento | Persistência no SQLite |
| :--- | :---: | :--- | :--- |
| `IDLE` | — | Registro inicial do `run` antes de o worker pool do orquestrador assumir a execução. | `INSERT INTO runs` com `status='IDLE'`. |
| `PREFLIGHT` | 30s | Valida `config.yaml`, verifica Docker daemon (`Ping`), `tflocal`/`terraform`, existência dos diretórios `legacy`/`target`, estado limpo de `git` e executabilidade da CLI BYO configurada (`--version`). Cria a `git worktree` inicial apontando para `target_base_sha`. | Atualiza `target_base_sha`, `target_best_sha`, `target_current_sha`; registra transição. |
| `DISCOVERING` | 120s | Executa `mc-worker discover` sobre `legacy` e `target`; valida e grava `.migrationcore/runs/<run_id>/test-plan.json`. | Atualiza `runs.test_plan_path`; emite eventos `stage.progress`. |
| `PROVISIONING` | 300s | Executa `mc-validator` até o estágio de *compile gate*, criação das redes Docker isoladas, LocalStack + `tflocal apply`, PostgreSQL twins, seed SQL e healthcheck das duas aplicações. | Emite `stage.progress` e `log.line` em `run_events`. |
| `VALIDATING` | 300s | Executa o replay diferencial HTTP, coleta probes de side-effects (PostgreSQL, SQS/DLQ, S3, DynamoDB), roda `load_scenarios` e grava `parity-report-iter-N.json`. | Grava `iterations` e `test_case_results` em transação única ao fim da etapa. |
| `EVALUATING` | 10s | Compara `parity_score` e `blocking_mismatches` contra `config.parity_score.min_score` e `best_parity_score`. Se houve melhora ou primeira iteração válida, promove `target_best_sha` e `best_parity_score`. | Atualiza `runs.best_parity_score`, `runs.target_best_sha` e `runs.current_parity_score`. |
| `HEALING_PREPARE` | 20s | Incrementa `attempt_number`, seleciona as falhas prioritárias (bloqueantes primeiro), aplica o motor de redação de segredos e grava `diagnostic-payload-attempt-N.json`. | `INSERT INTO healing_attempts` (`status='PREPARING'`). |
| `HEALING_RUNNING` | `ai.timeout_seconds` (180s) | Invoca a CLI BYO configurada em modo headless dentro da `git worktree`; coleta stream, valida caminhos modificados e limites de diff (`git status`/`numstat`), cria commit temporário se aprovado. | Atualiza `healing_attempts` (`APPLIED`, `POLICY_VIOLATION`, `TIMED_OUT`, `FAILED`). |
| `ROLLING_BACK` | 20s | Executa `git reset --hard <target_best_sha>` e `git clean -fd` na worktree isolada para descartar regressões ou violações de política de arquivo. | Atualiza `healing_attempts.status='ROLLED_BACK'` e `rollback_reason`. |
| `VERIFIED` | — | Estado terminal de sucesso. Executa teardown final de containers/redes mantendo `worktree` pronta para inspeção/exportação de patch. | `runs.status='VERIFIED'`, `finished_at`, emite `run.finished`. |
| `FAILED` | — | Estado terminal de falha. Garante teardown completo de containers/redes Docker via labels `mc.run_id=<run_id>`, preserva logs e relatórios para auditoria. | `runs.status='FAILED'`, `error_code`, `error_message`, `finished_at`. |
| `CANCELLED` | — | Estado terminal abortado pelo usuário (`POST /runs/{id}/cancel`). Cancela `context.Context`, envia `SIGKILL` ao grupo de processos (`-pgid`) e limpa containers/redes. | `runs.status='CANCELLED'`, `finished_at`, emite `run.finished`. |

---

## 2. Topologia de Infraestrutura Efêmera (*Twin Environment*)

O maior risco operacional ao rodar o serviço legado e o serviço migrado simultaneamente é **contaminação cruzada**: um serviço escrever no banco ou na fila do outro, ou ambos disputarem as portas `8080`, `5432` ou `4566`. O MigrationCore resolve isso por **duas redes Docker internas separadas** e **portas efêmeras no loopback do host**.

### 2.1 Diagrama de Topologia Docker & LocalStack

```mermaid
flowchart TD
    Validator["mc-validator (Host Loopback 127.0.0.1)"]
    Ryuk["Testcontainers Ryuk (Reaper por mc.run_id)"]

    subgraph NetLegacy["Rede Docker: mc-run-legacy (bridge internal=true)"]
        LegacyApp["Container: legacy-app (Mount :ro do repo legado)"]
        LegacyPG["Container: legacy-postgres (5432 interno)"]
        LegacyExtra["Container Opcional: legacy-broker (RabbitMQ/Redis se necessario)"]
    end

    subgraph NetTarget["Rede Docker: mc-run-target (bridge internal=true)"]
        TargetApp["Container: target-app (Build da git worktree isolada)"]
        TargetPG["Container: target-postgres (5432 interno)"]
        LocalStack["Container: target-localstack (4566 interno - SQS, S3, DynamoDB)"]
    end

    TFLocal["Runner tflocal (terraform apply contra LocalStack)"]

    Validator -->|"127.0.0.1:porta_dinamica_A -> 8080"| LegacyApp
    Validator -->|"127.0.0.1:porta_dinamica_B -> 5432 (Probes SQL)"| LegacyPG
    Validator -->|"127.0.0.1:porta_dinamica_C -> 8080"| TargetApp
    Validator -->|"127.0.0.1:porta_dinamica_D -> 5432 (Probes SQL)"| TargetPG
    Validator -->|"127.0.0.1:porta_dinamica_E -> 4566 (Probes AWS SDK)"| LocalStack
    TFLocal -->|"127.0.0.1:porta_dinamica_E -> 4566"| LocalStack

    LegacyApp -->|"postgres://legacy-postgres:5432"| LegacyPG
    LegacyApp -->|"amqp://legacy-broker:5672"| LegacyExtra
    TargetApp -->|"postgres://target-postgres:5432"| TargetPG
    TargetApp -->|"AWS_ENDPOINT_URL=http://target-localstack:4566"| LocalStack

    Ryuk -.->|"Remove ao final ou em crash"| NetLegacy
    Ryuk -.->|"Remove ao final ou em crash"| NetTarget
```

### 2.2 Regras Rígidas de Isolamento e Portas

1. **Zero portas fixas no host:** Todos os bindings de host publicados por `testcontainers-go` usam `127.0.0.1:0` (porta aleatória livre atribuída pelo kernel Linux). Duas execuções simultâneas ou serviços legados com a mesma porta interna (`8080`, `5432`) nunca colidem.
2. **Isolamento de rede (`internal: true`):** Tanto `mc-<run_id>-legacy` quanto `mc-<run_id>-target` são criadas como redes `bridge` com flag `Internal: true`.
   - Containers de dentro das redes **não enxergam a internet externa**, nem a VPC/AWS real, nem o outro ambiente *twin*.
   - A única ponte de entrada é o `mc-validator` rodando no host via portas loopback mapeadas por container.
3. **Nomes DNS determinísticos por rede:** Como cada lado possui sua própria rede Docker isolada, os nomes de serviço (`postgres`, `localstack`, `app`) nunca se cruzam entre legado e target.
4. **Provisionamento `tflocal`:**
   - Após o `target-localstack` responder saudável em `/_localstack/health`, o `mc-validator` injeta `AWS_ENDPOINT_URL=http://127.0.0.1:<porta_dinamica_E>` e credenciais dummy (`test`/`test`) em uma cópia temporária do diretório Terraform do alvo.
   - Executa `tflocal init -input=false -no-color` e `tflocal apply -auto-approve -input=false -no-color`, lendo `tflocal output -json` para repassar ARNs, URLs de fila SQS, nomes de buckets S3 e nomes de tabelas DynamoDB para as variáveis de ambiente de `target-app`.
5. **Reconciliação de estado entre casos de teste:**
   - Antes do bloco de testes, ambos os bancos PostgreSQL executam exatamente os mesmos arquivos de `validation.seed_sql` na mesma ordem.
   - Entre casos marcáveis com `reset_state_before: true` no `test-plan.json`, o validator executa `TRUNCATE ... RESTART IDENTITY CASCADE` (reaplicando seed), `PurgeQueue` nas filas SQS e limpeza de objetos/itens de teste para garantir determinismo absoluto.

---

## 3. Validação em Camadas (*Fail-Fast Gate*)

Para evitar que erros simples de compilação ou sintaxe disparem um provisionamento caro de Docker + LocalStack + `tflocal`, o `mc-validator` executa uma escada de verificação progressiva.

```mermaid
flowchart TD
    Start["Inicio da Iteracao N"] --> Gate1["Camada 1: Build e Compile Gate (worktree target)"]
    Gate1 -->|"Falha de compilacao/lint"| Exit13["Exit 13 -> Envia erro direto para HEALING_PREPARE"]
    Gate1 -->|"OK (segundos)"| Gate2["Camada 2: Testes Unitarios Locais (se configurados)"]
    Gate2 -->|"Falha unitaria"| Exit13
    Gate2 -->|"OK"| Gate3["Camada 3: tflocal validate e Docker Build"]
    Gate3 -->|"Erro HCL ou Dockerfile"| Exit12["Exit 12 -> Diagnostico de Infra/Build"]
    Gate3 -->|"OK"| Gate4["Camada 4: Provisionamento Twins, LocalStack e Seed SQL"]
    Gate4 -->|"Container crash ou healthcheck timeout"| Exit12
    Gate4 -->|"Twins saudaveis"| Gate5["Camada 5: Replay Diferencial HTTP + Side-Effects"]
    Gate5 --> Gate6["Camada 6: Load Scenarios (p50/p95/p99) e Calculo Parity Score"]
    Gate6 -->|"score >= min_score e 0 bloqueantes"| Exit0["Exit 0 -> VERIFIED"]
    Gate6 -->|"score < min_score ou bloqueantes > 0"| Exit2["Exit 2 -> parity-report.json -> EVALUATING"]
```

---

## 4. Fluxo Detalhado do Loop de *Self-Healing* via BYO-CLI

O loop de autocorreção combina execução autônoma de IA com garantias determinísticas de rollback e integridade de arquivos.

### 4.1 Diagrama de Sequência (`sequenceDiagram`)

```mermaid
sequenceDiagram
    autonumber
    participant Orch as "Orchestrator (backend)"
    participant Sec as "Secret Redactor"
    participant WT as "Worktree Manager (git)"
    participant CLI as "BYO-CLI Local (Headless)"
    participant Val as "mc-validator (Twins)"
    participant UI as "Control Plane (SSE)"

    Orch->>Orch: EVALUATING detecta divergencias (score 74.5 < 98.0)
    Orch->>Sec: Sanitiza logs, headers, payloads e diffs
    Sec-->>Orch: Dados redigidos sem segredos/PII
    Orch->>WT: Garante worktree posicionada em target_best_sha
    Orch->>Orch: Gera diagnostic-payload-attempt-N.json
    Orch->>UI: SSE event: healing.started (attempt N)

    Orch->>CLI: Executa CLI headless em worktree_dir (timeout 180s, stdin /dev/null)
    loop Streaming stdout/stderr
        CLI-->>Orch: Output do raciocinio e edicoes do agente
        Orch->>Sec: Redige linha antes de persistir
        Orch->>UI: SSE event: healing.output
    end
    CLI-->>Orch: Exit code 0

    Orch->>WT: Verifica git status, symlinks e allowlist/denylist
    alt Violacao de path ou limite de diff excedido
        WT-->>Orch: Policy Violation
        Orch->>WT: git reset --hard target_best_sha e git clean -fd (ROLLING_BACK)
        Orch->>UI: SSE event: healing.completed (ROLLED_BACK)
    else Mudancas validas dentro do escopo permitido
        WT->>WT: Cria commit temporario (mc-heal-attempt-N)
        Orch->>UI: SSE event: healing.completed (APPLIED)
        Orch->>Val: Re-executa mc-validator (iteration N+1)
        Val-->>Orch: Novo parity-report.json (ex: score 99.2)
        alt Regressao (new_score < best_parity_score)
            Orch->>WT: Rollback automatico para target_best_sha
            Orch->>UI: SSE event: run.state_changed (ROLLING_BACK)
        else Melhora ou Paridade atingida
            Orch->>Orch: Atualiza target_best_sha e best_parity_score
            Orch->>UI: SSE event: iteration.scored / run.finished (VERIFIED)
        end
    end
```

### 4.2 Critérios de Decisão de Aceite vs. Rollback

1. **Aceite e Promoção (`target_best_sha = resulting_commit_sha`):**
   - Ocorre quando a nova iteração passa no *compile gate*, executa os testes diferenciais e obtém `new_score > best_parity_score` (ou `new_score == best_parity_score` com redução em `blocking_mismatches`).
2. **Rollback Imediato (`ROLLING_BACK` -> `target_best_sha`):**
   - A CLI modificou qualquer arquivo fora de `security.allowed_paths` ou dentro de `security.forbidden_paths` (ex.: `config.yaml`, `validations/`, `.git/`).
   - O patch excedeu `security.max_files_modified` ou `security.max_diff_lines`.
   - A CLI falhou ou saiu por timeout deixando modificações parciais/corrompidas.
   - A nova iteração compilou, mas introduziu **regressão** (`new_score < best_parity_score`) ou aumentou o número de `blocking_mismatches` — evitando que a IA "ande para trás" quebrando casos que já passavam.
3. **Prevenção de Loop Cego entre Tentativas:**
   - Cada `diagnostic-payload.json` enviado na tentativa `N` inclui o array `previous_attempts`, listando exatamente o resumo do que foi tentado na tentativa `N-1` e por que falhou ou sofreu rollback. Isso impede que a CLI repita o mesmo patch inválido em loop.
