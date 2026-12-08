.PHONY: help build test test-e2e demo-setup dev clean

ROOT_DIR := $(CURDIR)
BIN_DIR  := $(ROOT_DIR)/bin
GO_MODULES := shared workers validations backend

help: ## Show available MigrationCore developer targets
	@awk 'BEGIN {FS = ":.*##"; printf "\nMigrationCore Targets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Compile bin/mc-server, bin/mc-worker, and bin/mc-validator
	@mkdir -p "$(BIN_DIR)"
	(cd backend && go build -o "$(BIN_DIR)/mc-server" ./cmd/mc-server)
	(cd workers && go build -o "$(BIN_DIR)/mc-worker" ./cmd/mc-worker)
	(cd validations && go build -o "$(BIN_DIR)/mc-validator" ./cmd/mc-validator)
	@echo "Built binaries in $(BIN_DIR):"
	@ls -lh "$(BIN_DIR)/mc-server" "$(BIN_DIR)/mc-worker" "$(BIN_DIR)/mc-validator"

test: ## Run go vet + go test -race across all Go modules and lint/typecheck/build in frontend/
	@test -z "$$(gofmt -l shared/ workers/ validations/ backend/)" || (echo "Run gofmt on:"; gofmt -l shared/ workers/ validations/ backend/; exit 1)
	@for mod in $(GO_MODULES); do \
		echo "=== Testing $$mod ==="; \
		(cd "$$mod" && go vet ./... && go test -race -count=1 ./...) || exit 1; \
	done
	@echo "=== Testing frontend/ ==="
	cd frontend && npm run lint && npx tsc --noEmit && npm run build

test-e2e: ## Execute end-to-end Docker/LocalStack/Self-Healing dogfooding integration test
	@echo "=== Running E2E Dogfooding Suite (//go:build integration) ==="
	(cd backend && go test -tags=integration -race -v -count=1 -timeout=12m ./internal/orchestrator -run TestE2EDogfoodFullPipeline)

demo-setup: ## Materialize isolated git repos under .demo-workspace/ and config.demo.yaml
	@bash examples/setup-demo.sh

dev: build ## Launch mc-server + Next.js Control Plane against config.demo.yaml with clean trap shutdown
	@if [ ! -f "$(ROOT_DIR)/config.demo.yaml" ] || [ ! -d "$(ROOT_DIR)/.demo-workspace/orders-target/.git" ]; then \
		bash examples/setup-demo.sh; \
	fi
	@echo "Starting MigrationCore backend (127.0.0.1:8080) and Control Plane (http://localhost:3000)..."
	@bash -c ' \
		set -euo pipefail; \
		"$(BIN_DIR)/mc-server" \
			--config "$(ROOT_DIR)/config.demo.yaml" \
			--worker-bin "$(BIN_DIR)/mc-worker" \
			--validator-bin "$(BIN_DIR)/mc-validator" & \
		SERVER_PID=$$!; \
		npm --prefix "$(ROOT_DIR)/frontend" run dev & \
		UI_PID=$$!; \
		cleanup() { \
			kill -TERM "$$SERVER_PID" "$$UI_PID" 2>/dev/null || true; \
			wait "$$SERVER_PID" "$$UI_PID" 2>/dev/null || true; \
		}; \
		trap cleanup INT TERM EXIT; \
		wait -n "$$SERVER_PID" "$$UI_PID" \
	'

clean: ## Remove bin/, .demo-workspace/, demo config/state, and lingering mc.managed=true Docker resources
	@rm -rf "$(BIN_DIR)" "$(ROOT_DIR)/.demo-workspace" "$(ROOT_DIR)/config.demo.yaml" "$(ROOT_DIR)/.migrationcore/demo-"*
	@if command -v docker >/dev/null 2>&1; then \
		cids=$$(docker ps -aq --filter label=mc.managed=true 2>/dev/null || true); \
		if [ -n "$$cids" ]; then docker rm -fv $$cids >/dev/null 2>&1 || true; fi; \
		nids=$$(docker network ls -q --filter label=mc.managed=true 2>/dev/null || true); \
		if [ -n "$$nids" ]; then docker network rm $$nids >/dev/null 2>&1 || true; fi; \
	fi
	@echo "Workspace and mc.managed Docker resources cleaned."
