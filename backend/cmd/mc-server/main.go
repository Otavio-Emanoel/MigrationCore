package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("mc-server", flag.ContinueOnError)
	configPath := fs.String("config", "config.yaml", "path to MigrationCore config.yaml")
	validateOnly := fs.Bool("validate-config", false, "validate config.yaml, initialize SQLite schema, and exit")
	checkFS := fs.Bool("check-fs", false, "verify legacy.repo_path and target.repo_path exist on disk")
	sqliteOverride := fs.String("sqlite-path", "", "override server.sqlite_path (useful for smoke checks)")

	if err := fs.Parse(args); err != nil {
		return ipc.ExitConfigError
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var valOpts []config.ValidateOption
	if *checkFS {
		absCfg, err := filepath.Abs(*configPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
			return ipc.ExitConfigError
		}
		valOpts = append(valOpts, config.WithFilesystemCheck(filepath.Dir(absCfg)))
	}

	cfg, _, cfgHash, err := config.Load(*configPath, valOpts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		var valErrs *config.ValidationErrors
		if errors.As(err, &valErrs) || os.IsNotExist(err) {
			return ipc.ExitConfigError
		}
		return ipc.ExitConfigError
	}

	dbPath := cfg.Server.SQLitePath
	if *sqliteOverride != "" {
		dbPath = *sqliteOverride
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "store init error: %v\n", err)
		return ipc.ExitInternalError
	}
	defer st.Close()

	redactor, err := security.NewRedactor(
		security.WithEnabled(cfg.ShouldRedactSecrets()),
		security.WithCustomPatterns(cfg.Security.CustomRedactPatterns),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "security redactor error: %v\n", err)
		return ipc.ExitConfigError
	}

	machine := orchestrator.NewMachine(st, cfg, redactor, orchestrator.NewEventBus())

	if *validateOnly {
		fmt.Printf("MigrationCore bootstrap verified: project=%s hash=%s sqlite=%s states=%d\n",
			cfg.Project.Name, cfgHash, dbPath, len(orchestrator.ValidStates()))
		return ipc.ExitOK
	}

	fmt.Printf("mc-server initialized (project=%s, sqlite=%s, addr=%s:%d). Waiting for shutdown signal (REST/SSE server scheduled for Phase 4)...\n",
		cfg.Project.Name, dbPath, cfg.Server.Host, cfg.Server.Port)
	_ = machine
	<-ctx.Done()
	return ipc.ExitOK
}
