# 06 — Architecture Decision Records (ADRs)

> **Escopo:** Registro formal das decisões arquiteturais estruturantes do **MigrationCore**, documentando o contexto, a escolha adotada, as consequências e as alternativas descartadas para manter alinhamento durante toda a implementação.

---

### ADR-001: Foco em Validação de Paridade Comportamental + Auto-Reparo vs. Tradução Genérica do Zero

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** Ferramentas modernas de IA (como Claude Code, Cursor e Amazon Q) já auxiliam desenvolvedores na tradução sintática de código legado para novas linguagens. Porém, o maior gargalo e risco em migrações reais está em **provar que o serviço migrado preserva exatamente os contratos HTTP, regras de negócio, efeitos colaterais em banco e integrações assíncronas** antes de chegar à produção. Construir um tradutor AST universal do zero para múltiplas linguagens multiplicaria o escopo e tornaria o MVP inviável para uma equipe enxuta.
* **Decisão:** Posicionar o MigrationCore como um **motor de verificação empírica de paridade comportamental e autocorreção guiada por diff**, assumindo que os repositórios legado e alvo já existem e delegando apenas patches cirúrgicos de regressão para o loop de *Self-Healing*.
* **Consequências Positivas:** Escopo viável e demonstrável de ponta a ponta; resolve uma lacuna real pouco atendida por ferramentas open-source; funciona de forma agnóstica à origem da migração (manual ou assistida por IA).
* **Trade-offs / Riscos:** Requer que o serviço alvo possua estrutura mínima containerizável (Dockerfile/compose) antes de iniciar uma execução.
* **Alternativas Descartadas:** Construir um compilador/transpilador AST genérico multi-linguagem completo na v1.

---

### ADR-002: Go como Linguagem Única para `backend/`, `workers/` e `validations/`

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** O sistema precisa gerenciar subprocessos concorrentes, streaming SSE contínuo, interação nativa com a API do Docker Engine, `testcontainers-go`, parsing AST e servidores HTTP de baixa latência, mantendo distribuição simples para uso local pelos desenvolvedores.
* **Decisão:** Adotar **Go 1.24+** para os três binários de backend/engine (`mc-server`, `mc-worker`, `mc-validator`).
* **Consequências Positivas:** Suporte de primeira classe a `testcontainers-go` e SDK oficial do Docker; concorrência idiomática com goroutines e `context.Context`; compilação em binários estáticos fáceis de empacotar e executar localmente; uso de `net/http` padrão sem overhead de frameworks pesados.
* **Trade-offs / Riscos:** Bindings de `tree-sitter` em Go exigem atenção à toolchain C/CGO caso sejam compilados diretamente no `mc-worker` (mitigado isolando o parser no binário `workers/`).
* **Alternativas Descartadas:** Python/FastAPI para orquestração (maior atrito para empacotamento local e gestão de threads/processos de streaming) ou Node.js no backend.

---

### ADR-003: Modelo Bring-Your-Own-CLI (BYO-CLI) Headless vs. Integração Direta com APIs de LLM

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** Desenvolvedores já pagam assinaturas ou possuem sessões autenticadas em CLIs locais de agentes de código (`claude`, `agy`, `gemini`, `codex`). Exigir chaves de API proprietárias acopladas a um único provedor aumentaria o atrito de adoção e obrigaria o MigrationCore a reimplementar ferramentas de leitura/edição de arquivos e loop de agente.
* **Decisão:** Orquestrar CLIs locais em modo *headless* através de uma interface `AgentRunner` em `backend/internal/agent`, executadas com stdin fechado e restrições estritas de worktree.
* **Consequências Positivas:** Zero custo de tokens para o projeto; zero lock-in de provedor de IA; aproveitamento imediato das ferramentas nativas de edição e navegação de código já maduras nessas CLIs.
* **Trade-offs / Riscos:** Flags não-interativas e formatos de streaming diferem entre CLIs e podem mudar entre versões, exigindo checagem no `PREFLIGHT` e adaptadores isolados por provedor.
* **Alternativas Descartadas:** Implementar um *agent loop* próprio consumindo diretamente SDKs HTTP de OpenAI/Anthropic.

---

### ADR-004: SQLite Embarcado em Modo WAL (`modernc.org/sqlite`) vs. PostgreSQL Externo

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** O MigrationCore é uma ferramenta *self-hosted* voltada para rodar na máquina local do desenvolvedor (ou runner de CI) com o mínimo possível de infraestrutura prévia para subir o próprio Control Plane.
* **Decisão:** Utilizar **SQLite** embarcado via driver Go puro `modernc.org/sqlite` em modo `WAL`, com conexão de escrita serializada (`MaxOpenConns=1`) e leitura concorrente, mantendo artefatos pesados (`parity-report.json`, diffs) em arquivos sob `.migrationcore/runs/`.
* **Consequências Positivas:** Experiência *zero-setup* (basta rodar o binário e abrir o navegador); ausência de CGO facilita builds reproduzíveis; histórico completo de runs, métricas e replay SSE (`run_events.seq`) sobrevive a reinícios do servidor.
* **Trade-offs / Riscos:** Não suporta escrita distribuída multi-nó (aceitável pois o produto é um orquestrador local por projeto).
* **Alternativas Descartadas:** Exigir um container PostgreSQL dedicado para o próprio Control Plane ou armazenar estado apenas em memória/arquivos JSON soltos.

---

### ADR-005: Isolamento com `git worktree` Efêmero e Redes Docker `internal` por Twin

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** Permitir que agentes autônomos de IA editem o repositório principal do usuário diretamente traz risco de perda de trabalho não commitado e modificações indesejadas em arquivos de teste/configuração. Da mesma forma, subir o serviço legado e o alvo na mesma rede Docker causaria colisão de portas e vazamento de dados entre os dois ambientes.
* **Decisão:**
  1. Executar toda modificação da IA exclusivamente dentro de uma `git worktree` isolada por `run_id`, protegida por guardião pós-edição e rollback via `git reset --hard`.
  2. Isolar os dois ambientes *twin* em redes Docker `bridge` separadas com `Internal: true` e portas de host dinâmicas (`127.0.0.1:0`).
* **Consequências Positivas:** Segurança total contra corrupção do código principal do desenvolvedor; zero conflito de portas mesmo com múltiplos serviços; impossibilidade de o código testado atingir internet ou AWS de produção.
* **Trade-offs / Riscos:** Consumo adicional de disco temporário por `worktree` e necessidade de limpeza explícita de órfãos (resolvida via política de retenção + Testcontainers Ryuk).
* **Alternativas Descartadas:** Clonar o repositório inteiro via `git clone` a cada tentativa (mais lento e pesado) ou rodar ambos os serviços em `docker network host`.

---

### ADR-006: IPC via Subprocessos (NDJSON + Artefatos JSON) vs. gRPC ou Message Broker

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** `workers/` e `validations/` executam tarefas pesadas em lote (parsing de AST, builds Docker, `tflocal apply`, replay de carga) sob limites rígidos de timeout e cancelamento.
* **Decisão:** Manter `mc-worker` e `mc-validator` como CLIs invocadas pelo `backend/` via `exec.CommandContext`, emitindo progresso estruturado em NDJSON no `stdout` e gravando resultados completos atomicamente em arquivos JSON versionados.
* **Consequências Positivas:** Desacoplamento forte de memória e crashes (um OOM ou panic em um worker não derruba o servidor HTTP/SSE); testabilidade direta via terminal (`mc-validator run ...`); facilidade para matar a árvore inteira de execução com `SIGKILL` no grupo de processos (`-pgid`).
* **Trade-offs / Riscos:** Exige versionamento explícito dos contratos JSON (`schema_version: "1.0"`) e parsing incremental de linhas no `backend/`.
* **Alternativas Descartadas:** Monólito único importando tudo em memória ou arquitetura com gRPC + RabbitMQ/Redis internos.

---

### ADR-007: Server-Sent Events (SSE) com Replay (`Last-Event-ID`) vs. WebSockets

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** O Control Plane precisa acompanhar logs em tempo real, transições de estado e progresso dos casos de teste. Toda interação de controle (iniciar run, cancelar, atualizar config, exportar patch) já é naturalmente modelada como chamadas REST idempotentes.
* **Decisão:** Usar **SSE** (`GET /api/v1/runs/{runId}/events`) apoiado na tabela `run_events` (chave `seq`) para replay automático via `Last-Event-ID`.
* **Consequências Positivas:** Comunicação unidirecional sobre HTTP padrão com reconexão nativa da API `EventSource` do navegador; trivial de depurar com `curl`; recuperação sem perda de eventos caso o usuário dê *refresh* na página no meio de uma migração.
* **Trade-offs / Riscos:** Limite clássico de 6 conexões HTTP/1.1 simultâneas por origem no navegador (mitigado abrindo apenas 1 stream SSE por aba ativa de run).
* **Alternativas Descartadas:** WebSockets (complexidade adicional de heartbeat, framing bidirecional e replay manual sem ganho real para este caso de uso).

---

### ADR-008: Validação em Camadas (*Fail-Fast*) e Foco Inicial em LocalStack Community

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** Subir LocalStack, aplicar Terraform (`tflocal`) e construir imagens Docker leva dezenas de segundos. Além disso, serviços avançados da AWS (como ECS completo ou RDS gerenciado) exigem licença LocalStack Pro ou emulação complexa, fugindo ao objetivo de uma ferramenta gratuita e acessível para devs.
* **Decisão:**
  1. Impor um portão *fail-fast* (`compile_gate_command` $\to$ testes unitários $\to$ `tflocal validate` $\to$ Docker/Twins) antes de executar o replay diferencial.
  2. Focar a emulação AWS da v1 nos serviços amplamente suportados pelo **LocalStack Community** (**SQS/DLQ**, **S3**, **DynamoDB** e **SNS**), mantendo bancos relacionais (**PostgreSQL**) em containers dedicados na mesma rede interna.
* **Consequências Positivas:** Reduz drasticamente o tempo de iteração quando a IA introduz erros de sintaxe; garante que qualquer desenvolvedor consiga rodar o MigrationCore gratuitamente sem licença paga do LocalStack.
* **Trade-offs / Riscos:** Arquiteturas que dependam exclusivamente de serviços exclusivos do LocalStack Pro (ex.: Cognito avançado, Step Functions complexas) exigirão extensões futuras ou mocks dedicados.
* **Alternativas Descartadas:** Requerer LocalStack Pro ou subir recursos reais em uma conta AWS sandbox a cada run.

---

### ADR-009: Normalização Declarativa de Campos Dinâmicos no Teste Diferencial

* **Status:** Aceita
* **Data:** 2026-12-07
* **Contexto:** Serviços reais geram valores não-determinísticos a cada requisição (UUIDs, `created_at`, ordem de itens em arrays sem `ORDER BY`, pequenas diferenças de arredondamento de ponto flutuante). Comparações byte-a-byte gerariam falsos negativos constantes e fariam o loop de *Self-Healing* entrar em pânico modificando código válido.
* **Decisão:** Implementar um pipeline determinístico e declarativo em `config.yaml` (`normalization`) com ordem fixa: whitelist de headers $\to$ ignore por JSONPath $\to$ regex scrubbers $\to$ ordenação de arrays por chave $\to$ tolerância numérica (`float_epsilon`) e temporal (`timestamp_tolerance_ms`).
* **Consequências Positivas:** Elimina falsos positivos no *Parity Score*; torna explícito e auditável na UI quais campos foram normalizados (`normalized_fields`).
* **Trade-offs / Riscos:** Uma regra de `ignore_json_paths` ampla demais pode mascarar um bug real se mal configurada pelo usuário (mitigado exibindo na UI exatamente os campos mascarados em cada caso).
* **Alternativas Descartadas:** Delegar a decisão de "se os payloads são equivalentes" para um LLM-as-a-Judge (não-determinístico, lento e caro).
