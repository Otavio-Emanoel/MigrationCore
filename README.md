# MigrationCore

> **Automated behavioral parity validation and self-healing engine for microservice migrations.**

Most AI migration tools stop at translating syntax. **MigrationCore** solves the hardest part of migrating a legacy microservice: **proving behavioral equivalence before anything reaches production.**

Given a **legacy service** and a **migrated target service** (written manually or generated via AI coding tools), MigrationCore spins up both in isolated ephemeral environments using **Testcontainers**, **LocalStack**, and **Terraform**, runs differential traffic and side-effect assertions, and orchestrates local **BYO-CLI** AI agents (e.g., Claude Code, Antigravity CLI) to automatically diagnose and patch regressions.

---

## Why MigrationCore?

- **Syntax translation is solved; confidence isn't.** Teams struggle to verify that a rewritten service preserves edge cases, HTTP status codes, database side effects, and async queue behavior.
- **No API key lock-in (Bring-Your-Own-CLI):** Instead of hardcoding paid LLM SDKs, MigrationCore drives local CLI coding agents installed on the developer's machine.
- **Ephemeral AWS Validation:** Infrastructure manifests (Terraform) and cloud dependencies (SQS, S3, DynamoDB, PostgreSQL) are provisioned and torn down locally via `tflocal` and Testcontainers.

---

## How It Works (4-Stage Pipeline)

1. **Contract Discovery (`workers/`)**
   Static analysis (AST / OpenAPI / SQL schema inspection) extracts HTTP endpoints, DTOs, environment variables, and cloud/database dependencies from both repositories to build a shared test plan.
2. **Ephemeral Twin Provisioning (`validations/`)**
   Spins up isolated environments for both the **legacy** and **target** services using Docker, Testcontainers, LocalStack, and `tflocal apply`.
3. **Differential & Side-Effect Testing (`validations/`)**
   Replays identical HTTP requests and load scenarios against both stacks simultaneously, comparing:
   - HTTP status codes and normalized JSON payloads (ignoring dynamic fields like UUIDs and timestamps)
   - Database row/state mutations (PostgreSQL)
   - Cloud side effects (SQS messages, DLQs, S3 objects)
   - Latency deltas
4. **BYO-CLI Self-Healing Loop (`backend/` + `frontend/`)**
   When a behavioral mismatch is detected, MigrationCore sends the exact request/response diff, container logs, and stack traces to the configured local AI CLI to patch the target repository, then re-runs validation until parity is reached (or max retries are hit).
   Every stage, diff, and parity score is streamed in real time to the **Next.js Control Plane**.

---

## Repository Structure

```text
MigrationCore/
├── backend/       # Go orchestrator, state machine, BYO-CLI runners, and SSE/API server
├── frontend/      # Next.js + TypeScript + Tailwind Control Plane UI
├── workers/       # AST/contract parsers and test-plan generators
├── validations/   # Testcontainers, LocalStack, Terraform (tflocal), and parity runners
└── config.yaml    # Root pipeline configuration (CLI provider, stacks, normalization rules, retries)
```

---

## Tech Stack

- **Orchestrator & Engine:** Go (Golang)
- **Control Plane UI:** Next.js, TypeScript, Tailwind CSS
- **Ephemeral Infra & IaC:** Docker, Testcontainers, LocalStack, Terraform (`tflocal`)
- **AI Execution Layer:** Bring-Your-Own-CLI adapters (Claude Code, Antigravity CLI, etc.)

---

## MVP Roadmap

- [ ] Root `config.yaml` schema and Go state machine core
- [ ] Contract discovery worker (OpenAPI / AST route extractor)
- [ ] Ephemeral twin runner (Legacy vs. Target with Testcontainers + LocalStack)
- [ ] Differential HTTP & side-effect comparator with field normalization
- [ ] BYO-CLI adapter with isolated git worktree patching & rollback
- [ ] Real-time Next.js Control Plane (Parity Score, live logs, and diff inspector)

---

## License

MIT