package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
	"github.com/migrationcore/migrationcore/workers/internal/planner"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: mc-worker discover --config <path> --run-id <uuid> --out <path> [--base-dir <dir>]")
		return ipc.ExitConfigError
	}

	subcmd := args[0]
	if subcmd != "discover" {
		fmt.Fprintf(stderr, "unknown subcommand %q (expected 'discover')\n", subcmd)
		return ipc.ExitConfigError
	}

	fs := flag.NewFlagSet("mc-worker discover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "config.yaml", "path to config.yaml")
	runID := fs.String("run-id", "", "UUID of the MigrationCore run")
	outPath := fs.String("out", "", "atomic output path for test-plan.json")
	baseDir := fs.String("base-dir", "", "optional base directory for resolving relative repo paths (defaults to config directory)")

	if err := fs.Parse(args[1:]); err != nil {
		return ipc.ExitConfigError
	}
	if strings.TrimSpace(*runID) == "" || strings.TrimSpace(*outPath) == "" {
		fmt.Fprintln(stderr, "missing required flags: --run-id and --out are mandatory")
		return ipc.ExitConfigError
	}

	absCfg, err := filepath.Abs(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "resolve config path: %v\n", err)
		return ipc.ExitConfigError
	}
	resolvedBase := *baseDir
	if resolvedBase == "" {
		resolvedBase = filepath.Dir(absCfg)
	}

	cfg, _, _, err := config.Load(absCfg)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return ipc.ExitConfigError
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	emitter := ipc.NewEmitter(stdout, "worker", *runID, 0)
	out, err := planner.Discover(ctx, cfg, planner.DiscoverOptions{
		BaseDir: resolvedBase,
		RunID:   *runID,
		Emitter: emitter,
	})
	if err != nil {
		fmt.Fprintf(stderr, "discovery error: %v\n", err)
		if errors.Is(err, planner.ErrZeroContracts) {
			return ipc.ExitDiscoveryError
		}
		return ipc.ExitDiscoveryError
	}

	digest, err := contracts.WriteAtomicJSON(*outPath, out.Plan)
	if err != nil {
		fmt.Fprintf(stderr, "write test-plan error: %v\n", err)
		return ipc.ExitInternalError
	}

	if err := emitter.EmitArtifactWritten(*outPath, digest); err != nil {
		fmt.Fprintf(stderr, "emit artifact event error: %v\n", err)
		return ipc.ExitInternalError
	}

	return ipc.ExitOK
}
