package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/api"
	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

const serverVersion = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("mc-server", flag.ContinueOnError)
	configPath := fs.String("config", "config.yaml", "path to MigrationCore config.yaml")
	validateOnly := fs.Bool("validate-config", false, "validate config.yaml, initialize SQLite schema, and exit")
	checkFS := fs.Bool("check-fs", false, "verify legacy.repo_path and target.repo_path exist on disk")
	sqliteOverride := fs.String("sqlite-path", "", "override server.sqlite_path (useful for smoke checks)")
	workerBin := fs.String("worker-bin", "mc-worker", "path or name of mc-worker binary")
	validatorBin := fs.String("validator-bin", "mc-validator", "path or name of mc-validator binary")

	if err := fs.Parse(args); err != nil {
		return ipc.ExitConfigError
	}

	absCfg, err := filepath.Abs(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return ipc.ExitConfigError
	}
	baseDir := filepath.Dir(absCfg)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var valOpts []config.ValidateOption
	if *checkFS {
		valOpts = append(valOpts, config.WithFilesystemCheck(baseDir))
	}

	cfg, cfgRaw, cfgHash, err := config.Load(absCfg, valOpts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		var valErrs *config.ValidationErrors
		if errors.As(err, &valErrs) || os.IsNotExist(err) {
			return ipc.ExitConfigError
		}
		return ipc.ExitConfigError
	}

	dbPath := resolveConfigPath(baseDir, cfg.Server.SQLitePath)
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

	if recovered, recErr := st.RecoverInterruptedRuns(ctx, "mc-server restarted before run completed"); recErr != nil {
		fmt.Fprintf(os.Stderr, "startup run recovery warning: %v\n", recErr)
	} else if recovered > 0 {
		fmt.Printf("mc-server recovered %d interrupted run(s) as FAILED (SERVER_RESTARTED)\n", recovered)
	}
	if rmContainers, rmNetworks, sweepErr := api.CleanupOrphanedDockerResources(ctx); sweepErr != nil {
		fmt.Fprintf(os.Stderr, "docker orphan sweep warning: %v\n", sweepErr)
	} else if rmContainers > 0 || rmNetworks > 0 {
		fmt.Printf("mc-server swept %d orphan container(s) and %d orphan network(s)\n", rmContainers, rmNetworks)
	}

	apiSrv := api.NewServer(api.ServerOptions{
		Store:           st,
		Config:          cfg,
		ConfigRaw:       cfgRaw,
		ConfigHash:      cfgHash,
		ConfigPath:      absCfg,
		BaseDir:         baseDir,
		Machine:         machine,
		Redactor:        redactor,
		WorkerBinary:    *workerBin,
		ValidatorBinary: *validatorBin,
		Version:         serverVersion,
	})
	_ = apiSrv.PruneRetention(ctx)

	addr := net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port))
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0, // Disabled so long-lived SSE /events streams remain open.
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("mc-server listening on http://%s (project=%s, sqlite=%s)\n",
			addr, cfg.Project.Name, dbPath)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
	case srvErr := <-errCh:
		if srvErr != nil {
			fmt.Fprintf(os.Stderr, "http server error: %v\n", srvErr)
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = apiSrv.Shutdown(shutdownCtx)
			return ipc.ExitInternalError
		}
		return ipc.ExitOK
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = httpServer.Shutdown(shutdownCtx)
	_ = apiSrv.Shutdown(shutdownCtx)
	return ipc.ExitOK
}

func resolveConfigPath(baseDir, p string) string {
	if p == "" || p == ":memory:" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Clean(filepath.Join(baseDir, p))
}
