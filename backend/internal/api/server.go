package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/migrationcore/migrationcore/backend/internal/config"
	"github.com/migrationcore/migrationcore/backend/internal/healer"
	"github.com/migrationcore/migrationcore/backend/internal/orchestrator"
	"github.com/migrationcore/migrationcore/backend/internal/sandbox"
	"github.com/migrationcore/migrationcore/backend/internal/security"
	"github.com/migrationcore/migrationcore/backend/internal/store"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

const defaultServerVersion = "0.1.0"

// RunExecutor executes a newly created IDLE run asynchronously until a terminal state.
type RunExecutor interface {
	Execute(ctx context.Context, runID string) error
}

// RunnerFactory constructs a RunExecutor bound to the active config, machine, and redactor.
type RunnerFactory func(cfg *config.Config, machine *orchestrator.Machine, redactor *security.Redactor) RunExecutor

// ServerOptions configures the HTTP Control Plane REST + SSE server.
type ServerOptions struct {
	Store           *store.Store
	Config          *config.Config
	ConfigRaw       []byte
	ConfigHash      string
	ConfigPath      string
	BaseDir         string
	Machine         *orchestrator.Machine
	Redactor        *security.Redactor
	WorkerBinary    string
	ValidatorBinary string
	Version         string
	SSEKeepalive    time.Duration
	RunnerFactory   RunnerFactory
	PreflightFunc   func(ctx context.Context) PreflightReport
}

// Server exposes the MigrationCore Control Plane REST API and SSE event stream.
type Server struct {
	store           *store.Store
	configPath      string
	baseDir         string
	workerBinary    string
	validatorBinary string
	version         string
	startedAt       time.Time
	sseKeepalive    time.Duration
	runnerFactory   RunnerFactory
	preflightFunc   func(ctx context.Context) PreflightReport

	cfgMu    sync.RWMutex
	cfg      *config.Config
	cfgRaw   []byte
	cfgHash  string
	redactor *security.Redactor
	machine  *orchestrator.Machine

	runsMu     sync.Mutex
	activeRuns map[string]context.CancelFunc

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup
}

// NewServer initializes an API Server instance.
func NewServer(opts ServerOptions) *Server {
	baseCtx, baseCancel := context.WithCancel(context.Background())

	redactor := opts.Redactor
	if redactor == nil {
		redactor, _ = security.NewRedactor()
	}

	bus := orchestrator.NewEventBus()
	if opts.Machine != nil && opts.Machine.Bus() != nil {
		bus = opts.Machine.Bus()
	}
	machine := opts.Machine
	if machine == nil && opts.Store != nil && opts.Config != nil {
		machine = orchestrator.NewMachine(opts.Store, opts.Config, redactor, bus)
	}

	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = defaultServerVersion
	}
	workerBin := strings.TrimSpace(opts.WorkerBinary)
	if workerBin == "" {
		workerBin = "mc-worker"
	}
	validatorBin := strings.TrimSpace(opts.ValidatorBinary)
	if validatorBin == "" {
		validatorBin = "mc-validator"
	}
	keepalive := opts.SSEKeepalive
	if keepalive <= 0 {
		keepalive = 15 * time.Second
	}

	rawCopy := make([]byte, len(opts.ConfigRaw))
	copy(rawCopy, opts.ConfigRaw)

	s := &Server{
		store:           opts.Store,
		configPath:      opts.ConfigPath,
		baseDir:         opts.BaseDir,
		workerBinary:    workerBin,
		validatorBinary: validatorBin,
		version:         ver,
		startedAt:       time.Now().UTC(),
		sseKeepalive:    keepalive,
		runnerFactory:   opts.RunnerFactory,
		preflightFunc:   opts.PreflightFunc,
		cfg:             opts.Config,
		cfgRaw:          rawCopy,
		cfgHash:         opts.ConfigHash,
		redactor:        redactor,
		machine:         machine,
		activeRuns:      make(map[string]context.CancelFunc),
		baseCtx:         baseCtx,
		baseCancel:      baseCancel,
	}

	if s.runnerFactory == nil {
		s.runnerFactory = s.defaultRunnerFactory
	}
	return s
}

func (s *Server) defaultRunnerFactory(cfg *config.Config, machine *orchestrator.Machine, redactor *security.Redactor) RunExecutor {
	return orchestrator.NewPipelineRunner(orchestrator.PipelineOptions{
		Machine:    machine,
		Store:      s.store,
		Config:     cfg,
		ConfigPath: s.configPath,
		BaseDir:    s.baseDir,
		Executor:   orchestrator.NewCLIExecutor(s.workerBinary, s.validatorBinary, redactor),
		Redactor:   redactor,
	})
}

// Handler returns the HTTP router wrapped with security, CORS, and recovery middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/preflight", s.handlePreflight)
	mux.HandleFunc("GET /api/v1/config", s.handleGetConfig)
	mux.HandleFunc("PUT /api/v1/config", s.handlePutConfig)
	mux.HandleFunc("POST /api/v1/runs", s.handleCreateRun)
	mux.HandleFunc("GET /api/v1/runs", s.handleListRuns)
	mux.HandleFunc("GET /api/v1/runs/{runId}", s.handleGetRun)
	mux.HandleFunc("POST /api/v1/runs/{runId}/cancel", s.handleCancelRun)
	mux.HandleFunc("GET /api/v1/runs/{runId}/plan", s.handleGetPlan)
	mux.HandleFunc("GET /api/v1/runs/{runId}/iterations/{iteration}/report", s.handleGetIterationReport)
	mux.HandleFunc("GET /api/v1/runs/{runId}/healing", s.handleGetHealing)
	mux.HandleFunc("POST /api/v1/runs/{runId}/export-patch", s.handleExportPatch)
	mux.HandleFunc("DELETE /api/v1/runs/{runId}/worktree", s.handleDeleteWorktree)
	mux.HandleFunc("GET /api/v1/runs/{runId}/events", s.handleRunEventsSSE)

	return s.withMiddleware(mux)
}

// Shutdown cancels all active run executions and waits for background run goroutines to exit.
func (s *Server) Shutdown(ctx context.Context) error {
	s.baseCancel()

	s.runsMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeRuns))
	for _, cancel := range s.activeRuns {
		cancels = append(cancels, cancel)
	}
	s.runsMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) currentRedactor() *security.Redactor {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.redactor
}

func (s *Server) currentBus() *orchestrator.EventBus {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if s.machine != nil {
		return s.machine.Bus()
	}
	return nil
}

func (s *Server) currentConfigSnapshot() (*config.Config, []byte, string, *orchestrator.Machine, *security.Redactor) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	raw := make([]byte, len(s.cfgRaw))
	copy(raw, s.cfgRaw)
	return s.cfg, raw, s.cfgHash, s.machine, s.redactor
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	uptime := int64(time.Since(s.startedAt).Seconds())
	if err := s.store.Ping(r.Context()); err != nil {
		writeProblem(w, r, s.currentRedactor(), http.StatusServiceUnavailable, "SQLITE_UNAVAILABLE",
			"SQLite store unavailable", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        s.version,
		"sqlite":         "connected",
		"uptime_seconds": uptime,
	})
}

func (s *Server) handlePreflight(w http.ResponseWriter, r *http.Request) {
	if s.preflightFunc != nil {
		writeJSON(w, http.StatusOK, s.preflightFunc(r.Context()))
		return
	}
	cfg, _, _, _, redactor := s.currentConfigSnapshot()
	var runner healer.AgentRunner
	if cfg != nil {
		runner = healer.NewCLIAdapter(cfg.AI, redactor)
	}
	report := RunPreflight(r.Context(), cfg, s.baseDir, s.workerBinary, s.validatorBinary, runner, redactor)
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, raw, hash, _, redactor := s.currentConfigSnapshot()
	if cfg == nil {
		writeProblem(w, r, redactor, http.StatusInternalServerError, "CONFIG_UNLOADED",
			"Configuration unavailable", "server configuration is not loaded")
		return
	}
	writeJSON(w, http.StatusOK, buildConfigResponse(cfg, raw, hash, redactor))
}

type putConfigRequest struct {
	RawYAML string `json:"raw_yaml"`
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()

	var req putConfigRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_REQUEST",
			"Invalid JSON request body", err.Error())
		return
	}
	if strings.TrimSpace(req.RawYAML) == "" {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_CONFIG_YAML",
			"Empty config YAML", "raw_yaml must not be empty")
		return
	}

	cfg, oldRaw, _, machine, oldRedactor := s.currentConfigSnapshot()
	if cfg != nil {
		active, activeID, err := s.store.HasActiveRun(r.Context(), cfg.Project.Name)
		if err != nil {
			writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
				"Failed to verify active runs", err.Error())
			return
		}
		if active {
			writeProblem(w, r, redactor, http.StatusConflict, "RUN_CONFLICT",
				"Active migration run already exists",
				fmt.Sprintf("Cannot modify config.yaml while run %s is active", activeID))
			return
		}
	}

	rawYAMLToSave := restoreRedactedSecrets([]byte(req.RawYAML), oldRaw)

	newCfg, newHash, err := config.Parse(rawYAMLToSave)
	if err != nil {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_CONFIG_YAML",
			"Configuration validation failed", err.Error())
		return
	}

	// Reject project rename if new project also has an active run.
	if active, activeID, err := s.store.HasActiveRun(r.Context(), newCfg.Project.Name); err == nil && active {
		writeProblem(w, r, redactor, http.StatusConflict, "RUN_CONFLICT",
			"Active migration run already exists",
			fmt.Sprintf("Cannot switch to project %s while run %s is active", newCfg.Project.Name, activeID))
		return
	}

	if s.configPath != "" {
		if err := writeFileAtomic(s.configPath, rawYAMLToSave); err != nil {
			writeProblem(w, r, redactor, http.StatusInternalServerError, "CONFIG_WRITE_FAILED",
				"Failed to persist config.yaml", err.Error())
			return
		}
	}

	newRedactor, err := security.NewRedactor(
		security.WithEnabled(newCfg.ShouldRedactSecrets()),
		security.WithCustomPatterns(newCfg.Security.CustomRedactPatterns),
	)
	if err != nil {
		writeProblem(w, r, oldRedactor, http.StatusBadRequest, "INVALID_CONFIG_YAML",
			"Invalid security redaction regex", err.Error())
		return
	}

	var bus *orchestrator.EventBus
	if machine != nil {
		bus = machine.Bus()
	} else {
		bus = orchestrator.NewEventBus()
	}
	newMachine := orchestrator.NewMachine(s.store, newCfg, newRedactor, bus)

	s.cfgMu.Lock()
	s.cfg = newCfg
	s.cfgRaw = append([]byte(nil), rawYAMLToSave...)
	s.cfgHash = newHash
	s.redactor = newRedactor
	s.machine = newMachine
	s.cfgMu.Unlock()

	writeJSON(w, http.StatusOK, buildConfigResponse(newCfg, rawYAMLToSave, newHash, newRedactor))
}

type createRunRequest struct {
	Trigger                    string `json:"trigger"`
	OverrideMaxHealingAttempts *int   `json:"override_max_healing_attempts"`
}

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	cfg, raw, hash, machine, redactor := s.currentConfigSnapshot()
	if cfg == nil || machine == nil {
		writeProblem(w, r, redactor, http.StatusUnprocessableEntity, "INVALID_CONFIG",
			"Configuration not loaded", "Valid config.yaml is required before starting a run")
		return
	}

	var req createRunRequest
	if err := decodeJSON(w, r, &req, true); err != nil {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_REQUEST",
			"Invalid JSON request body", err.Error())
		return
	}
	if req.OverrideMaxHealingAttempts != nil {
		v := *req.OverrideMaxHealingAttempts
		if v < 0 || v > 10 {
			writeProblem(w, r, redactor, http.StatusUnprocessableEntity, "INVALID_OVERRIDE",
				"Invalid max healing attempts override", "override_max_healing_attempts must be between 0 and 10")
			return
		}
	}

	redactedSnapshot := string(redactConfigYAML(raw, redactor))
	if hash == "" {
		sum := sha256.Sum256(raw)
		hash = "sha256:" + hex.EncodeToString(sum[:])
	}

	run, err := machine.CreateRun(r.Context(), orchestrator.CreateRunInput{
		ConfigSnapshotYAML:         redactedSnapshot,
		ConfigHash:                 hash,
		OverrideMaxHealingAttempts: req.OverrideMaxHealingAttempts,
	})
	if err != nil {
		if errors.Is(err, orchestrator.ErrActiveRunConflict) {
			writeProblem(w, r, redactor, http.StatusConflict, "RUN_CONFLICT",
				"Active migration run already exists", err.Error())
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "RUN_CREATE_FAILED",
			"Failed to create migration run", err.Error())
		return
	}

	exec := s.runnerFactory(cfg, machine, redactor)
	runCtx, runCancel := context.WithCancel(s.baseCtx)

	s.runsMu.Lock()
	s.activeRuns[run.ID] = runCancel
	s.runsMu.Unlock()

	s.wg.Add(1)
	go func(id string, ctx context.Context, cancel context.CancelFunc, runner RunExecutor) {
		defer s.wg.Done()
		defer func() {
			cancel()
			s.runsMu.Lock()
			delete(s.activeRuns, id)
			s.runsMu.Unlock()
		}()
		_ = runner.Execute(ctx, id)
		_ = s.PruneRetention(context.Background())
	}(run.ID, runCtx, runCancel, exec)

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":                   run.ID,
		"project_name":         run.ProjectName,
		"status":               run.Status,
		"current_iteration":    run.CurrentIteration,
		"best_parity_score":    run.BestParityScore,
		"max_healing_attempts": run.MaxHealingAttempts,
		"created_at":           run.CreatedAt,
	})
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()
	q := r.URL.Query()

	statusFilter := strings.TrimSpace(q.Get("status"))
	if statusFilter != "" {
		if _, err := orchestrator.ParseState(statusFilter); err != nil {
			writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_STATUS_FILTER",
				"Invalid run status filter", err.Error())
			return
		}
	}

	limit := 20
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > 100 {
			writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_PAGINATION",
				"Invalid limit query parameter", "limit must be an integer between 1 and 100")
			return
		}
		limit = v
	}

	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_PAGINATION",
				"Invalid offset query parameter", "offset must be a non-negative integer")
			return
		}
		offset = v
	}

	runs, total, err := s.store.ListRuns(r.Context(), store.ListRunsFilter{
		Status: statusFilter,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to list runs", err.Error())
		return
	}

	items := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		healingCount := 0
		if attempts, err := s.store.ListHealingAttempts(r.Context(), run.ID); err == nil {
			healingCount = len(attempts)
		}
		items = append(items, map[string]any{
			"id":                     run.ID,
			"project_name":           run.ProjectName,
			"status":                 run.Status,
			"current_iteration":      run.CurrentIteration,
			"best_parity_score":      run.BestParityScore,
			"current_parity_score":   run.CurrentParityScore,
			"max_healing_attempts":   run.MaxHealingAttempts,
			"healing_attempts_count": healingCount,
			"error_code":             nullStringPtr(run.ErrorCode),
			"created_at":             run.CreatedAt,
			"finished_at":            run.FinishedAt,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	transitions, err := s.store.ListTransitions(r.Context(), runID)
	if err != nil {
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to list run transitions", err.Error())
		return
	}
	iterations, err := s.store.ListIterations(r.Context(), runID)
	if err != nil {
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to list run iterations", err.Error())
		return
	}
	// Present iterations in chronological ascending order in run detail.
	sort.Slice(iterations, func(i, j int) bool {
		return iterations[i].IterationNumber < iterations[j].IterationNumber
	})

	attempts, _ := s.store.ListHealingAttempts(r.Context(), runID)

	trOut := make([]map[string]any, 0, len(transitions))
	for _, tr := range transitions {
		trOut = append(trOut, map[string]any{
			"from_state": tr.FromState,
			"to_state":   tr.ToState,
			"reason":     tr.Reason,
			"created_at": tr.CreatedAt,
		})
	}

	iterOut := make([]map[string]any, 0, len(iterations))
	for _, it := range iterations {
		iterOut = append(iterOut, map[string]any{
			"iteration_number":    it.IterationNumber,
			"commit_sha":          it.CommitSHA,
			"status":              it.Status,
			"parity_score":        it.ParityScore,
			"total_cases":         it.TotalCases,
			"passed_cases":        it.PassedCases,
			"failed_cases":        it.FailedCases,
			"blocking_mismatches": it.BlockingMismatches,
			"duration_ms":         it.DurationMS,
			"created_at":          it.CreatedAt,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":                     run.ID,
		"project_name":           run.ProjectName,
		"status":                 run.Status,
		"legacy_path":            run.LegacyPath,
		"target_path":            run.TargetPath,
		"worktree_path":          run.WorktreePath,
		"worktree_available":     isExistingDir(run.WorktreePath),
		"test_plan_available":    run.TestPlanPath != "",
		"legacy_commit_sha":      run.LegacyCommitSHA,
		"target_base_sha":        run.TargetBaseSHA,
		"target_best_sha":        run.TargetBestSHA,
		"target_current_sha":     run.TargetCurrentSHA,
		"best_parity_score":      run.BestParityScore,
		"current_parity_score":   run.CurrentParityScore,
		"current_iteration":      run.CurrentIteration,
		"max_healing_attempts":   run.MaxHealingAttempts,
		"healing_attempts_count": len(attempts),
		"error_code":             nullStringPtr(run.ErrorCode),
		"error_message":          nullStringPtr(redactor.RedactString(run.ErrorMessage)),
		"created_at":             run.CreatedAt,
		"updated_at":             run.UpdatedAt,
		"finished_at":            run.FinishedAt,
		"transitions":            trOut,
		"iterations":             iterOut,
	})
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	_, _, _, machine, redactor := s.currentConfigSnapshot()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	if st, err := orchestrator.ParseState(run.Status); err == nil && st.IsTerminal() {
		writeProblem(w, r, redactor, http.StatusConflict, "RUN_ALREADY_TERMINAL",
			"Run is already in terminal state", fmt.Sprintf("Run %q is already in state %s", runID, run.Status))
		return
	}

	s.runsMu.Lock()
	cancelFn, hasActive := s.activeRuns[runID]
	s.runsMu.Unlock()
	if hasActive {
		cancelFn()
	}

	if machine != nil {
		if _, err := machine.Cancel(r.Context(), runID, "cancelled_by_user"); err != nil {
			if !errors.Is(err, orchestrator.ErrTerminalState) && !errors.Is(err, orchestrator.ErrInvalidTransition) {
				writeProblem(w, r, redactor, http.StatusInternalServerError, "CANCEL_FAILED",
					"Failed to cancel run", err.Error())
				return
			}
		}
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":      runID,
		"status":  string(orchestrator.StateCANCELLED),
		"message": "Cancellation signal dispatched to orchestrator",
	})
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	if strings.TrimSpace(run.TestPlanPath) == "" {
		writeProblem(w, r, redactor, http.StatusNotFound, "TEST_PLAN_NOT_READY",
			"Test plan not generated yet", fmt.Sprintf("Run %q has not completed discovery", runID))
		return
	}

	plan, err := contracts.ReadJSON[contracts.TestPlan](run.TestPlanPath)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, os.ErrNotExist) {
			writeProblem(w, r, redactor, http.StatusNotFound, "TEST_PLAN_NOT_FOUND",
				"Test plan file missing", err.Error())
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "TEST_PLAN_READ_FAILED",
			"Failed to read test-plan.json", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleGetIterationReport(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()
	runID := r.PathValue("runId")

	iterStr := r.PathValue("iteration")
	iterNum, err := strconv.Atoi(iterStr)
	if err != nil || iterNum < 1 {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_ITERATION",
			"Invalid iteration number", "iteration must be a positive integer")
		return
	}

	iter, err := s.store.GetIteration(r.Context(), runID, iterNum)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "ITERATION_NOT_FOUND",
				"Iteration report not found", fmt.Sprintf("Iteration %d for run %q does not exist", iterNum, runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load iteration", err.Error())
		return
	}

	report, err := contracts.ReadJSON[contracts.ParityReport](iter.ReportPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeProblem(w, r, redactor, http.StatusNotFound, "REPORT_FILE_MISSING",
				"Parity report file not found", err.Error())
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "REPORT_READ_FAILED",
			"Failed to read parity report", err.Error())
		return
	}

	q := r.URL.Query()
	onlyFailed := strings.EqualFold(strings.TrimSpace(q.Get("only_failed")), "true")
	caseID := strings.TrimSpace(q.Get("case_id"))
	if onlyFailed || caseID != "" {
		filtered := make([]contracts.CaseParityResult, 0, len(report.Cases))
		for _, c := range report.Cases {
			if onlyFailed && c.Passed {
				continue
			}
			if caseID != "" && c.CaseID != caseID {
				continue
			}
			filtered = append(filtered, c)
		}
		report.Cases = filtered
	}

	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleGetHealing(w http.ResponseWriter, r *http.Request) {
	redactor := s.currentRedactor()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	attempts, err := s.store.ListHealingAttempts(r.Context(), runID)
	if err != nil {
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to list healing attempts", err.Error())
		return
	}

	out := make([]map[string]any, 0, len(attempts))
	for _, att := range attempts {
		var files []string
		if strings.TrimSpace(att.FilesModifiedJSON) != "" {
			_ = json.Unmarshal([]byte(att.FilesModifiedJSON), &files)
		}
		if files == nil {
			files = []string{}
		}

		patchDiff := ""
		if strings.TrimSpace(att.PatchDiffPath) != "" {
			if raw, readErr := os.ReadFile(att.PatchDiffPath); readErr == nil {
				patchDiff = redactor.RedactString(string(raw))
			}
		}

		var diagPayload any
		if strings.TrimSpace(att.DiagnosticPath) != "" {
			if raw, readErr := os.ReadFile(att.DiagnosticPath); readErr == nil {
				redacted := redactor.RedactString(string(raw))
				var parsed map[string]any
				if jsonErr := json.Unmarshal([]byte(redacted), &parsed); jsonErr == nil {
					diagPayload = parsed
				}
			}
		}

		out = append(out, map[string]any{
			"attempt_number":       att.AttemptNumber,
			"iteration_number":     att.IterationNumber,
			"provider":             att.Provider,
			"model":                att.Model,
			"base_commit_sha":      att.BaseCommitSHA,
			"resulting_commit_sha": nullStringPtr(att.ResultingCommitSHA),
			"status":               att.Status,
			"rollback_reason":      nullStringPtr(redactor.RedactString(att.RollbackReason)),
			"files_modified":       files,
			"lines_added":          att.LinesAdded,
			"lines_removed":        att.LinesRemoved,
			"duration_ms":          att.DurationMS,
			"cli_exit_code":        att.CLIExitCode,
			"created_at":           att.CreatedAt,
			"finished_at":          att.FinishedAt,
			"patch_diff":           patchDiff,
			"diagnostic":           diagPayload,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":             run.ID,
		"run_status":         run.Status,
		"target_base_sha":    run.TargetBaseSHA,
		"target_best_sha":    run.TargetBestSHA,
		"worktree_path":      run.WorktreePath,
		"worktree_available": isExistingDir(run.WorktreePath),
		"attempts":           out,
	})
}

type exportPatchRequest struct {
	Mode       string `json:"mode"`
	BranchName string `json:"branch_name"`
}

func (s *Server) handleExportPatch(w http.ResponseWriter, r *http.Request) {
	cfg, _, _, _, redactor := s.currentConfigSnapshot()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	if st, err := orchestrator.ParseState(run.Status); err == nil && !st.IsTerminal() {
		writeProblem(w, r, redactor, http.StatusConflict, "RUN_STILL_ACTIVE",
			"Run is still active", fmt.Sprintf("Cannot export patch while run %q is in state %s", runID, run.Status))
		return
	}

	var req exportPatchRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_REQUEST",
			"Invalid JSON request body", err.Error())
		return
	}

	if run.TargetBaseSHA == "" || run.TargetBestSHA == "" {
		writeProblem(w, r, redactor, http.StatusUnprocessableEntity, "EXPORT_SHAS_MISSING",
			"Run has no exportable commit SHAs", "target_base_sha or target_best_sha is empty")
		return
	}

	sb := s.sandboxForRun(run, cfg)
	var wt *sandbox.Worktree
	if isExistingDir(run.WorktreePath) {
		wt = &sandbox.Worktree{
			RunID:   run.ID,
			Path:    run.WorktreePath,
			BaseSHA: run.TargetBaseSHA,
		}
	}

	switch req.Mode {
	case "download_patch":
		diffText, err := sb.ExportPatch(r.Context(), wt, run.TargetBaseSHA, run.TargetBestSHA)
		if err != nil {
			writeProblem(w, r, redactor, http.StatusInternalServerError, "PATCH_EXPORT_FAILED",
				"Failed to generate unified patch", err.Error())
			return
		}
		shortID := run.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		w.Header().Set("Content-Type", "text/x-diff; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="migrationcore-%s.patch"`, shortID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(diffText))

	case "create_branch":
		branch := strings.TrimSpace(req.BranchName)
		if branch == "" {
			shortID := run.ID
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			branch = fmt.Sprintf("migrationcore/%s-%s", sanitizeBranchSegment(run.ProjectName), shortID)
		}
		if err := sb.CreateExportBranch(r.Context(), branch, run.TargetBestSHA); err != nil {
			writeProblem(w, r, redactor, http.StatusUnprocessableEntity, "BRANCH_CREATE_FAILED",
				"Failed to create export branch", err.Error())
			return
		}
		targetRepo := resolvePath(s.baseDir, run.TargetPath)
		if wt != nil && wt.Path != "" {
			targetRepo = wt.Path
		}
		filesChanged := countChangedFiles(r.Context(), targetRepo, run.TargetBaseSHA, run.TargetBestSHA)
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":                "create_branch",
			"branch_name":         branch,
			"base_commit_sha":     run.TargetBaseSHA,
			"exported_commit_sha": run.TargetBestSHA,
			"files_changed":       filesChanged,
		})

	default:
		writeProblem(w, r, redactor, http.StatusBadRequest, "INVALID_EXPORT_MODE",
			"Unsupported export mode", "mode must be 'download_patch' or 'create_branch'")
	}
}

func (s *Server) handleDeleteWorktree(w http.ResponseWriter, r *http.Request) {
	cfg, _, _, _, redactor := s.currentConfigSnapshot()
	runID := r.PathValue("runId")

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, redactor, http.StatusNotFound, "RUN_NOT_FOUND",
				"Run not found", fmt.Sprintf("Run %q does not exist", runID))
			return
		}
		writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
			"Failed to load run", err.Error())
		return
	}

	if st, err := orchestrator.ParseState(run.Status); err == nil && !st.IsTerminal() {
		writeProblem(w, r, redactor, http.StatusConflict, "RUN_STILL_ACTIVE",
			"Run is still active", fmt.Sprintf("Cannot discard worktree while run %q is in state %s", runID, run.Status))
		return
	}

	removedPath := run.WorktreePath
	removed := false
	if strings.TrimSpace(run.WorktreePath) != "" {
		sb := s.sandboxForRun(run, cfg)
		wt := &sandbox.Worktree{
			RunID:   run.ID,
			Path:    run.WorktreePath,
			BaseSHA: run.TargetBaseSHA,
		}
		if err := sb.RemoveWorktree(r.Context(), wt); err != nil && isExistingDir(run.WorktreePath) {
			writeProblem(w, r, redactor, http.StatusInternalServerError, "WORKTREE_REMOVE_FAILED",
				"Failed to remove preserved worktree", err.Error())
			return
		}
		empty := ""
		if err := s.store.UpdateRunProgress(r.Context(), store.RunProgressUpdate{
			RunID:        run.ID,
			WorktreePath: &empty,
			UpdatedAt:    time.Now().UTC(),
		}); err != nil {
			writeProblem(w, r, redactor, http.StatusInternalServerError, "STORE_ERROR",
				"Failed to clear worktree path", err.Error())
			return
		}
		removed = true
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":        runID,
		"removed":       removed,
		"worktree_path": removedPath,
		"message":       "Preserved worktree cleaned up",
	})
}

// PruneRetention enforces server.retention_max_runs by deleting oldest terminal runs
// along with their on-disk artifact directories and any lingering worktrees.
func (s *Server) PruneRetention(ctx context.Context) error {
	cfg, _, _, _, _ := s.currentConfigSnapshot()
	if cfg == nil || s.store == nil || cfg.Server.RetentionMaxRuns <= 0 {
		return nil
	}
	pruned, err := s.store.PruneTerminalRuns(ctx, cfg.Server.RetentionMaxRuns)
	if err != nil {
		return err
	}
	if len(pruned) == 0 {
		return nil
	}

	artifactsRoot := resolvePath(s.baseDir, cfg.Server.ArtifactsDir)
	for _, r := range pruned {
		if r.WorktreePath != "" && isExistingDir(r.WorktreePath) {
			_ = s.sandboxForRun(&r, cfg).RemoveWorktree(context.Background(), &sandbox.Worktree{
				RunID:   r.ID,
				Path:    r.WorktreePath,
				BaseSHA: r.TargetBaseSHA,
			})
		}
		if artifactsRoot != "" {
			_ = os.RemoveAll(filepath.Join(artifactsRoot, r.ID))
		}
	}
	return nil
}

// CleanupOrphanedDockerResources sweeps lingering containers and networks labeled mc.managed=true
// (for example after an unclean process termination).
func CleanupOrphanedDockerResources(ctx context.Context) (int, int, error) {
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return 0, 0, nil
	}

	cleanCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	var removedContainers, removedNetworks int
	cOut, cErr := exec.CommandContext(cleanCtx, dockerBin, "ps", "-aq", "--filter", "label=mc.managed=true").Output()
	if cErr == nil {
		var cIDs []string
		for _, id := range strings.Fields(string(cOut)) {
			if id != "" {
				cIDs = append(cIDs, id)
			}
		}
		if len(cIDs) > 0 {
			args := append([]string{"rm", "-fv"}, cIDs...)
			if _, err := exec.CommandContext(cleanCtx, dockerBin, args...).CombinedOutput(); err == nil {
				removedContainers = len(cIDs)
			}
		}
	}

	nOut, nErr := exec.CommandContext(cleanCtx, dockerBin, "network", "ls", "-q", "--filter", "label=mc.managed=true").Output()
	if nErr == nil {
		var nIDs []string
		for _, id := range strings.Fields(string(nOut)) {
			if id != "" {
				nIDs = append(nIDs, id)
			}
		}
		if len(nIDs) > 0 {
			args := append([]string{"network", "rm"}, nIDs...)
			if _, err := exec.CommandContext(cleanCtx, dockerBin, args...).CombinedOutput(); err == nil {
				removedNetworks = len(nIDs)
			}
		}
	}

	return removedContainers, removedNetworks, nil
}

func (s *Server) sandboxForRun(run *store.Run, cfg *config.Config) *sandbox.Manager {
	targetRepo := resolvePath(s.baseDir, run.TargetPath)
	legacyRepo := resolvePath(s.baseDir, run.LegacyPath)
	worktreesDir := ""
	var secCfg config.SecurityConfig
	if cfg != nil {
		worktreesDir = resolvePath(s.baseDir, cfg.Server.WorktreesDir)
		secCfg = cfg.Security
	}
	if worktreesDir == "" && run.WorktreePath != "" {
		worktreesDir = filepath.Dir(run.WorktreePath)
	}
	return sandbox.NewManager(targetRepo, legacyRepo, worktreesDir, secCfg)
}

func buildConfigResponse(cfg *config.Config, raw []byte, hash string, redactor *security.Redactor) map[string]any {
	maskedYAML := string(redactConfigYAML(raw, redactor))
	return map[string]any{
		"config_hash": hash,
		"raw_yaml":    maskedYAML,
		"parsed": map[string]any{
			"project_name":         cfg.Project.Name,
			"project_description":  cfg.Project.Description,
			"legacy_repo_path":     cfg.Legacy.RepoPath,
			"legacy_language":      cfg.Legacy.Language,
			"legacy_framework":     cfg.Legacy.Framework,
			"target_repo_path":     cfg.Target.RepoPath,
			"target_language":      cfg.Target.Language,
			"target_framework":     cfg.Target.Framework,
			"ai_provider":          cfg.AI.Provider,
			"ai_model":             cfg.AI.Model,
			"min_parity_score":     cfg.EffectiveMinParityScore(),
			"max_healing_attempts": cfg.EffectiveMaxHealingAttempts(),
			"server_host":          cfg.Server.Host,
			"server_port":          cfg.Server.Port,
		},
	}
}

const redactedSecretMarker = "[REDACTED:SECRET]"

var sensitiveYAMLKeys = map[string]bool{
	"password":    true,
	"secret":      true,
	"token":       true,
	"api_key":     true,
	"private_key": true,
}

func redactConfigYAML(raw []byte, redactor *security.Redactor) []byte {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		if redactor != nil {
			return []byte(redactor.RedactString(string(raw)))
		}
		return raw
	}
	maskSensitiveYAMLNode(&doc, redactor)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		if redactor != nil {
			return []byte(redactor.RedactString(string(raw)))
		}
		return raw
	}
	_ = enc.Close()
	return buf.Bytes()
}

func maskSensitiveYAMLNode(node *yaml.Node, redactor *security.Redactor) {
	if node == nil {
		return
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valNode := node.Content[i+1]
			lowerKey := strings.ToLower(strings.TrimSpace(keyNode.Value))
			if isSensitiveKey(lowerKey) && valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!str" && valNode.Value != "" {
				valNode.Value = redactedSecretMarker
				continue
			}
			if valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!str" && redactor != nil {
				valNode.Value = redactor.RedactString(valNode.Value)
				continue
			}
			maskSensitiveYAMLNode(valNode, redactor)
		}
		return
	}
	for _, child := range node.Content {
		maskSensitiveYAMLNode(child, redactor)
	}
}

func restoreRedactedSecrets(incomingRaw, previousRaw []byte) []byte {
	if !bytes.Contains(incomingRaw, []byte(redactedSecretMarker)) || len(previousRaw) == 0 {
		return incomingRaw
	}
	var inDoc, prevDoc yaml.Node
	if err := yaml.Unmarshal(incomingRaw, &inDoc); err != nil {
		return incomingRaw
	}
	if err := yaml.Unmarshal(previousRaw, &prevDoc); err != nil {
		return incomingRaw
	}
	if !restoreNodeSecrets(&inDoc, &prevDoc) {
		return incomingRaw
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&inDoc); err != nil {
		_ = enc.Close()
		return incomingRaw
	}
	_ = enc.Close()
	return buf.Bytes()
}

func restoreNodeSecrets(inNode, prevNode *yaml.Node) bool {
	if inNode == nil || prevNode == nil {
		return false
	}
	changed := false
	if inNode.Kind == yaml.MappingNode && prevNode.Kind == yaml.MappingNode {
		prevMap := make(map[string]*yaml.Node, len(prevNode.Content)/2)
		for i := 0; i+1 < len(prevNode.Content); i += 2 {
			prevMap[prevNode.Content[i].Value] = prevNode.Content[i+1]
		}
		for i := 0; i+1 < len(inNode.Content); i += 2 {
			key := inNode.Content[i].Value
			inVal := inNode.Content[i+1]
			prevVal, ok := prevMap[key]
			if !ok {
				continue
			}
			if inVal.Kind == yaml.ScalarNode && prevVal.Kind == yaml.ScalarNode && inVal.Value == redactedSecretMarker {
				inVal.Value = prevVal.Value
				changed = true
				continue
			}
			if restoreNodeSecrets(inVal, prevVal) {
				changed = true
			}
		}
		return changed
	}
	limit := min(len(inNode.Content), len(prevNode.Content))
	for i := 0; i < limit; i++ {
		if restoreNodeSecrets(inNode.Content[i], prevNode.Content[i]) {
			changed = true
		}
	}
	return changed
}

func isSensitiveKey(k string) bool {
	if sensitiveYAMLKeys[k] {
		return true
	}
	for suffix := range sensitiveYAMLKeys {
		if strings.HasSuffix(k, "_"+suffix) {
			return true
		}
	}
	return false
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func countChangedFiles(ctx context.Context, repoDir, baseSHA, bestSHA string) int {
	cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "git", "-C", repoDir, "diff", "--name-only", baseSHA, bestSHA)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func sanitizeBranchSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "patch"
	}
	return out
}

func nullStringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func isExistingDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
