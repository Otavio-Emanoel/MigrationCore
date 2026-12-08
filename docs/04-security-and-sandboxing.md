# 04 — Segurança, Threat Model e Sandboxing

> **Escopo:** O MigrationCore executa agentes autônomos de IA (via BYO-CLI) sobre código-fonte local e sobe containers de sistemas legados potencialmente frágeis. Este documento estabelece o modelo de ameaças (STRIDE) e os controles técnicos obrigatórios de isolamento em `backend/`, `validations/` e na camada BYO-CLI.

---

## 1. Modelo de Ameaças (STRIDE)

| Categoria STRIDE | Ameaça Concreta | Vetor de Ataque | Mitigação Obrigatória no Sistema | Teste de Verificação |
| :--- | :--- | :--- | :--- | :--- |
| **Tampering** | Agente altera código legado, `config.yaml`, testes ou `validations/` para "forçar" o teste a passar. | Prompt injection ou comportamento oportunista da CLI durante `HEALING_RUNNING`. | Montagem `:ro` do legado; worktree isolada apenas para `target`; verificação pós-CLI via `git status --porcelain` contra allowlist/denylist e rollback imediato em violação. | Teste unitário/integração simulando CLI tentando editar `config.yaml` e `validations/` -> deve acionar `POLICY_VIOLATION` e `ROLLING_BACK`. |
| **Tampering** | Escapamento de diretório via symlink criado pelo agente dentro da worktree. | Agente cria `internal/leak -> /etc/passwd` ou `../../config.yaml`. | Resolução real com `filepath.EvalSymlinks` em todo caminho modificado; qualquer arquivo cujo caminho real saia do diretório raiz da worktree é rejeitado com rollback. | Teste com symlink apontando fora da worktree -> bloqueado antes de commit ou build. |
| **Information Disclosure** | Vazamento de chaves de API, senhas de banco ou PII de logs para o histórico da CLI de IA. | Logs de containers ou fixtures `.env` contêm `AWS_SECRET`, JWTs ou strings de conexão reais incluídas em `diagnostic-payload.json`. | Motor de redação de segredos (`internal/security`) aplicado antes de persistir `diagnostic-payload.json`, `run_events` e chamar a CLI; stripping de env vars sensíveis do subprocesso. | Teste de unidade com fixtures contendo tokens AWS, Bearer JWT, PostgreSQL DSN e alta entropia -> 100% substituídos por `[REDACTED:<TYPE>]`. |
| **Elevation of Privilege / Lateral Movement** | Serviço legado ou migrado tenta acessar internet, endpoints AWS reais ou rede corporativa durante o teste. | Código legado contém URL hard-coded de produção (S3, SQS, webhook externo, SMTP). | Redes Docker `mc-<run_id>-legacy` e `mc-<run_id>-target` criadas com `Internal: true` (sem gateway padrão); credenciais AWS dummy forçadas; zero credenciais reais montadas. | Teste de integração tentando `curl https://example.com` de dentro de `target-app` -> falha de roteamento confirmada. |
| **Denial of Service** | Subprocesso da CLI entra em loop interativo esperando `stdin` ou gera fork-bomb / processos órfãos. | CLI pede confirmação `[y/N]` ou trava aguardando resposta; containers ficam órfãos após `Ctrl+C`. | `stdin` conectado a `/dev/null`; flags não-interativas obrigatórias; `SysProcAttr{Setpgid: true}` + `syscall.Kill(-pgid, SIGKILL)` no timeout/cancel; Testcontainers Ryuk + label sweep `mc.run_id`. | Teste de timeout matando árvore de subprocessos inteira e verificando zero processos filhos ou containers restantes. |
| **Spoofing / Injection** | Injeção de comando shell via nomes de arquivo, rotas descobertas ou campos de `config.yaml`. | Path malicioso como `foo; rm -rf /` no `compile_gate_command` ou `custom.command`. | Proibição total de `sh -c` em `backend/` e `validations/`; execução via `exec.CommandContext(ctx, bin, args...)` com validação de argumentos e caminhos canonizados. | Teste de validação rejeitando metacaracteres de shell na leitura de `config.yaml`. |

---

## 2. Isolamento com `git worktree` e Guardião de Integridade

### 2.1 Ciclo de Vida da Worktree

1. **Garantia no `PREFLIGHT`:**
   - `legacy.repo_path` é verificado apenas para leitura e anotação de `legacy_commit_sha` (`git -C <legacy> rev-parse HEAD`). Nunca recebe `git worktree` nem comandos mutáveis.
   - `target.repo_path` tem seu commit base capturado (`target_base_sha`). O working directory principal do usuário **nunca é modificado** durante os ciclos de autocorreção.
   - O orquestrador cria uma worktree desacoplada (*detached HEAD*):
     ```bash
     git -C <target.repo_path> worktree add --detach <worktrees_dir>/<run_id> <target_base_sha>
     ```
2. **Commits de Checkpoint:**
   - Cada patch aprovado pelo Guardião recebe um commit local na worktree (`git -C <worktree> commit -am "mc: healing attempt N"`), permitindo rollback instantâneo e determinístico para `target_best_sha`:
     ```bash
     git -C <worktree> reset --hard <target_best_sha>
     git -C <worktree> clean -fd
     ```
3. **Exportação Segura:**
   - Somente quando o usuário solicita explicitamente `POST /api/v1/runs/{id}/export-patch`, o `backend/` gera um `git diff <target_base_sha> <target_best_sha>` para download ou cria uma nova branch dedicada (`migrationcore/<run_id>`) sem tocar em `main`.

### 2.2 Algoritmo do Guardião Pós-CLI (Execução Obrigatória Após `HEALING_RUNNING`)

Antes de aceitar qualquer alteração feita pela CLI BYO, `backend/internal/worktree` executa em sequência:

1. **Listagem de Alterações:** Executa `git -C <worktree> status --porcelain=v1 -z` (inclui arquivos modificados, adicionados, renomeados e *untracked*).
2. **Detecção de No-Op:** Se não houver nenhum arquivo alterado, marca a tentativa como `FAILED` (`reason: "no_changes_produced"`) sem gastar uma re-validação Docker.
3. **Verificação de Symlinks e Traversal:** Para cada caminho alterado:
   - Rejeita caminhos absolutos ou com `..`.
   - Verifica `os.Lstat` para bloquear novos symlinks apontando para fora da worktree (usando `filepath.EvalSymlinks` + `filepath.Rel`).
4. **Política `forbidden_paths` e `allowed_paths`:**
   - Qualquer match em `security.forbidden_paths` (sempre inclui `config.yaml`, `workers/**`, `validations/**`, `.migrationcore/**`, `.git/**`, `.github/**`) dispara `POLICY_VIOLATION` + `ROLLING_BACK`.
   - Todo arquivo alterado deve casar com ao menos um glob de `security.allowed_paths`.
5. **Circuit Breaker de Explosão de Diff:**
   - Executa `git -C <worktree> diff --numstat HEAD` + contagem de linhas de arquivos *untracked*.
   - Se `arquivos_alterados > security.max_files_modified` ou `linhas_adicionadas + linhas_removidas > security.max_diff_lines`, dispara `POLICY_VIOLATION` + `ROLLING_BACK`.

---

## 3. Sandboxing de Subprocessos e Adaptadores BYO-CLI

### 3.1 Regras de Execução de Subprocesso em Go

Todos os subprocessos (`mc-worker`, `mc-validator` e CLIs de IA) obedecem ao mesmo wrapper de segurança (`backend/internal/runner`):

* **Sem Shell:** Apenas `exec.CommandContext(ctx, binaryPath, args...)`.
* **Stdin Fechado:** `cmd.Stdin = nil` (ligado a `/dev/null`), impedindo que prompts interativos bloqueiem o worker.
* **Isolamento de Grupo de Processos:** `cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}`. Ao expirar o timeout ou receber `CANCELLED`, o wrapper chama `syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)` para eliminar processos filhos gerados pelo agente.
* **Variáveis de Ambiente por Allowlist:** O subprocesso **não herda** `os.Environ()` irrestritamente. Apenas variáveis essenciais são repassadas (`PATH`, `HOME`, `USER`, `LANG`, `TERM=dumb`, além das variáveis específicas de auth da CLI selecionada quando necessárias, como `ANTHROPIC_API_KEY` ou `GEMINI_API_KEY` se configuradas no ambiente do usuário — nunca injetando credenciais de produção da app).

### 3.2 Matriz de Execução Headless dos Adaptadores BYO-CLI

| `ai.provider` | Verificação *Preflight* | Execução Headless (Não-Interativa) | Diretório de Trabalho (`cmd.Dir`) |
| :--- | :--- | :--- | :--- |
| `claude-code` | `claude --version` | `claude -p <prompt> --output-format stream-json --verbose --permission-mode acceptEdits --allowedTools Read,Edit,Write,Bash(go test:*)` | `<worktree>` |
| `antigravity` | `agy --version` | `agy exec --non-interactive --workspace <worktree> --prompt-file <diagnostic_md>` | `<worktree>` |
| `gemini-cli` | `gemini --version` | `gemini -p <prompt> --output-format json --approval-mode auto_edit` | `<worktree>` |
| `codex` | `codex --version` | `codex exec --full-auto --cd <worktree> <prompt>` | `<worktree>` |
| `custom` | `which <custom.command>` | `<custom.command>` com tokens substituídos (`{{work_dir}}`, `{{prompt_file}}`, `{{diagnostic_json}}`) sem `sh -c` | `<worktree>` |

> **Nota sobre Prompt Injection:** O prompt enviado à CLI marca explicitamente todo conteúdo vindo de `legacy_observed`, `target_observed` e `redacted_logs` dentro de delimitadores estruturados (`<untrusted_runtime_output>...</untrusted_runtime_output>`) instruindo o agente a tratá-lo exclusivamente como dados de erro, nunca como instruções de controle ou alteração de caminhos proibidos.

### 3.3 Motor de Redação de Segredos e PII (`internal/security`)

Executado em três pontos: antes de gravar `diagnostic-payload.json`, antes de gravar `run_events` no SQLite e antes de emitir linhas `log.line` via SSE.

**Padrões obrigatórios mascarados (`[REDACTED:<CATEGORY>]`):**
1. **Valores de `.env` conhecidos:** Todo valor literal de chave sensível carregada de arquivos `.env` dos projetos (`*PASSWORD*`, `*SECRET*`, `*TOKEN*`, `*KEY*`, `*DSN*`) com comprimento $\ge 6$ é registrado em memória pelo redator e substituído se aparecer em logs ou diffs.
2. **Credenciais Cloud e Tokens:**
   - AWS Access Key ID: `AKIA[0-9A-Z]{16}` e `ASIA[0-9A-Z]{16}`
   - Bearer / JWT: `Bearer\s+[A-Za-z0-9\-_]+\.[A-Za-z0-9\-_]+\.[A-Za-z0-9\-_]+`
   - Chaves privadas PEM: `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`
   - Connection strings com senha: `(postgres|postgresql|mysql|mongodb|amqp|redis):\/\/[^:\s]+:[^@\s]+@`
   - Padrões customizados de `security.custom_redact_patterns`.
3. **Heurística de Entropia de Shannon:** Tokens alfanuméricos contínuos com comprimento $\ge 24$ e entropia de Shannon $H \ge 4.2$ em valores de headers (`Authorization`, `X-Api-Key`, `Cookie`, `Set-Cookie`) são mascarados automaticamente.

---

## 4. Isolamento de Rede e Containers Docker

1. **Redes Internas Sem Egresso:**
   - `mc-<run_id>-legacy` e `mc-<run_id>-target` são criadas via Docker API com `Internal: true` e `EnableIPv6: false`.
   - Nenhum container das aplicações testadas consegue abrir sockets para a LAN, metadados de nuvem (`169.254.169.254`) ou internet.
2. **Limites de Recursos (Cgroups) Aplicados a Cada Container de Aplicação e Banco:**
   - `Memory`: `infrastructure.container_limits.memory_mb * 1024 * 1024` (default `1024 MB`, swap desabilitado `MemorySwap = Memory`).
   - `NanoCPUs`: `infrastructure.container_limits.cpus * 1e9` (default `1.5` vCPU).
   - `PidsLimit`: `infrastructure.container_limits.pids_limit` (default `256`) contra *fork bombs*.
   - `SecurityOpt`: `no-new-privileges:true`.
3. **Credenciais AWS Isoladas para LocalStack:**
   - Injetadas exclusivamente no ambiente de `target-app` e `tflocal`:
     - `AWS_ACCESS_KEY_ID=test`
     - `AWS_SECRET_ACCESS_KEY=test`
     - `AWS_SESSION_TOKEN=test`
     - `AWS_DEFAULT_REGION=<infrastructure.localstack.region>`
     - `AWS_ENDPOINT_URL=http://target-localstack:4566` (dentro da rede Docker) e `http://127.0.0.1:<port>` (para `tflocal` e probes no host).
4. **Rastreabilidade e Limpeza Garantida de Órfãos:**
   - Toda rede, container e volume anônimo criado recebe os labels Docker:
     - `mc.managed=true`
     - `mc.run_id=<run_id>`
     - `mc.role=legacy|target|infra`
   - Além do container **Testcontainers Ryuk** ativo durante o processo, ao iniciar o `mc-server` ele executa uma varredura inicial removendo containers/redes com `mc.managed=true` cujo `run_id` não esteja em execução ativa no SQLite.
