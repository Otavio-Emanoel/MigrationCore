---
name: migrationcore-sdd-guard
description: Use sempre ao planejar, implementar ou revisar qualquer módulo do MigrationCore (backend/, workers/, validations/, frontend/ ou config.yaml).
---

# MigrationCore — Guarda de Spec-Driven Development (SDD)

Esta skill garante aderência estrita às especificações arquiteturais em `docs/` antes, durante e após qualquer alteração de código no repositório **MigrationCore**.

## Regras Obrigatórias

### 1. Leitura Prévia das Especificações (`/docs`)
Antes de escrever ou alterar qualquer código em `backend/`, `workers/`, `validations/`, `frontend/` ou `config.yaml`, leia os documentos relevantes em `/docs`:
- Arquitetura, pacotes e schema SQLite: `docs/01-architecture.md`
- Máquina de estados, fluxos e topologia: `docs/02-flows-and-diagrams.md`
- Contratos (`config.yaml`, `test-plan.json`, `parity-report.json`, `diagnostic-payload.json`) e fórmula do Parity Score: `docs/03-data-contracts.md`
- Segurança, `git worktree`, sandboxing e redação de segredos: `docs/04-security-and-sandboxing.md`
- Endpoints REST `/api/v1`, SSE e wireframes: `docs/05-api-and-control-plane.md`
- Decisões arquiteturais (ADRs): `docs/06-adrs.md`
- Fases e critérios de aceite: `docs/07-implementation-plan.md`

### 2. Proibição Absoluta de Placeholders
- **Nunca** deixe stubs, implementações fictícias, dados mockados onde deveria haver integração real, nem comentários `// TODO`, `// FIXME` ou `TBD`.
- Todo código entregue deve ser completo, compilável e pronto para o critério de aceite da fase correspondente.

### 3. Fidelidade Exata aos Contratos de Dados
- Nomes de campos JSON, YAML, tabelas SQLite, estados da máquina (`IDLE` a `VERIFIED`/`FAILED`/`CANCELLED`), códigos de saída (`0, 2, 10..14, 1`) e endpoints REST/SSE devem corresponder **exatamente** ao definido em `docs/03-data-contracts.md` e `docs/05-api-and-control-plane.md`.
- Se uma mudança exigir alteração de contrato, atualize a especificação em `/docs` de forma explícita antes de alterar o código.

### 4. Gate Obrigatório de Verificação Antes de Concluir
Nenhuma tarefa pode ser dada como concluída sem executar e aprovar o gate correspondente após a última edição:
- **Módulos Go (`backend/`, `workers/`, `validations/`):**
  ```bash
  go test -race ./...
  go vet ./...
  ```
- **Control Plane (`frontend/`):**
  ```bash
  npm run build
  ```
