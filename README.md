# MigrationCore

> **Self-hosted behavioral parity validator and BYO-CLI self-healing orchestrator for microservice migrations.**

MigrationCore goes beyond syntax translation by proving behavioral equivalence between a **legacy microservice** and a **migrated target microservice** before production rollout. It spins up isolated ephemeral twin stacks using **Testcontainers**, **PostgreSQL**, **LocalStack**, and **Terraform (`tflocal`)**, executes deterministic differential HTTP and side-effect assertions, computes a multi-dimensional **Parity Score**, and drives local headless AI CLIs inside sandboxed `git worktree` copies to heal detected regressions.

---

## Architecture Overview

MigrationCore is organized as a Go workspace (`go.work`) plus a Next.js App Router Control Plane:

```text
MigrationCore/
├── shared/       # Shared config loader/validator, data contracts (test-plan, parity-report, diagnostic), NDJSON IPC
├── workers/      # Static contract discovery CLI (`mc-worker`): OpenAPI 3.x, source parsers, SQL DDL, Terraform/Compose IaC
├── validations/  # Ephemeral twin runner CLI (`mc-validator`): Testcontainers, PostgreSQL, LocalStack + Terraform, probes & scorer
├── backend/      # Control Plane daemon (`mc-server`): SQLite WAL store, 12-state machine, git worktree Tamper Guard, BYO-CLI healer, REST/SSE API
├── frontend/     # Next.js 15 + TypeScript + Tailwind Control Plane UI (`/` dashboard, parity breakdown, diff inspector, healing timeline)
├── examples/     # Full containerized demo pair (`orders-legacy` Node/Express -> `orders-target` Go + Terraform + LocalStack)
├── docs/         # Immutable Spec-Driven Development architecture, flows, contracts, security & API docs
└── Makefile      # Developer ergonomics (`build`, `test`, `test-e2e`, `demo-setup`, `dev`, `clean`)
```

---

## Prerequisites

* **Docker Engine** (running daemon reachable by the current user)
* **Go** `1.24+` (tested with `1.26.11`)
* **Node.js** `20+` and `npm` (tested with Node `22.23.1`)
* **Git** `2.30+` (for `git worktree` sandboxing and branch/patch export)
* **Terraform / `tflocal`** *(optional — if absent on `$PATH`, `mc-validator` automatically falls back to containerized `hashicorp/terraform:1.9` wired to the ephemeral LocalStack network)*
* **BYO-CLI Provider** *(optional for live healing)*: `claude` (`claude-code`), `agy` (`antigravity`), `gemini` (`gemini-cli`), `codex`, or `custom`.

---

## Quickstart (3 Steps)

1. **Build the engine binaries (`bin/mc-server`, `bin/mc-worker`, `bin/mc-validator`):**
   ```bash
   make build
   ```
2. **Materialize isolated demo Git repositories (`.demo-workspace/`) and `config.demo.yaml`:**
   ```bash
   make demo-setup
   ```
3. **Start the Control Plane backend (`127.0.0.1:8080`) and Web UI (`http://localhost:3000`):**
   ```bash
   make dev
   ```

Press `Ctrl+C` to stop both processes cleanly, or run `make clean` to remove build outputs, `.demo-workspace/`, and any managed Docker resources (`label=mc.managed=true`).

---

## 12-State Execution Engine & Security Guardrails

Runs persist in embedded **SQLite (WAL mode)** and progress through 12 deterministic states:

`IDLE` &rarr; `PREFLIGHT` &rarr; `DISCOVERING` &rarr; `PROVISIONING` &rarr; `VALIDATING` &rarr; `EVALUATING` &rarr; (`HEALING_PREPARE` &rarr; `HEALING_RUNNING` &rarr; `ROLLING_BACK`)* &rarr; `VERIFIED` | `FAILED` | `CANCELLED`

* **Isolated Git Worktree Sandboxing:** The user's primary working tree is never edited during healing; all AI edits happen in `.migrationcore/worktrees/<runId>`.
* **Tamper Guard:** Rejects symlink escapes outside the worktree, forbidden path modifications (`config.yaml`, `workers/**`, `validations/**`, `.git/**`), or excessive diffs (`max_files_modified`, `max_diff_lines`), triggering automatic rollback to `target_best_sha`.
* **Secret Redaction (`security.Redactor`):** Masks PEM private keys, DSN credentials, JWT bearer tokens, AWS keys, `.env` secrets, and high-entropy sensitive headers before persistence, SSE streaming, or AI prompt generation.
* **Rollback on Regression:** If a healed build lowers `ParityScore` below `best_parity_score`, the orchestrator transitions to `ROLLING_BACK` and restores the best checkpoint commit.

---

## Parity Score Dimensions

Each validation iteration scores active dimensions and renormalizes weights dynamically across observed probes:

| Dimension | Default Weight | What Is Verified Differentially |
| :--- | :---: | :--- |
| `http` | 40% | Status codes, whitelisted headers, and JSON bodies after dynamic path/regex/float normalization |
| `postgres` | 25% | Per-table row count deltas and normalized column diffs across `orders` and monitored tables |
| `sqs` | 15% | Messages published to target queues and unwanted deviations routed to Dead Letter Queues (`-dlq`) |
| `s3` | 10% | Object counts, `Content-Type`, byte size delta, and SHA-256 checksums |
| `dynamodb` | 5% | Audited item count deltas and normalized attribute diffs |
| `latency` | 5% | Concurrent load profile `p95` regression and error rate bounds |

---

## Testing & Verification

```bash
# Unit/integration Go tests (-race) + Next.js lint, typecheck, and production build
make test

# Full end-to-end dogfooding test (Docker + PostgreSQL + LocalStack + Terraform + Self-Healing Loop)
make test-e2e
```
