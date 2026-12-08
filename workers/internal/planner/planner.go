package planner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/shared/ipc"
	"github.com/migrationcore/migrationcore/workers/internal/parser/iac"
	"github.com/migrationcore/migrationcore/workers/internal/parser/openapi"
	"github.com/migrationcore/migrationcore/workers/internal/parser/source"
	"github.com/migrationcore/migrationcore/workers/internal/parser/sql"
)

// ErrZeroContracts is returned when static discovery finds no HTTP endpoints to validate.
var ErrZeroContracts = errors.New("zero HTTP contracts discovered")

var pathParamPlaceholderRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// DriftFinding captures a structural contract mismatch surfaced during static discovery.
type DriftFinding struct {
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Detail   string `json:"detail"`
}

// DiscoverOptions parameterizes static contract discovery and test-plan synthesis.
type DiscoverOptions struct {
	BaseDir string
	RunID   string
	Emitter *ipc.Emitter
	Now     func() time.Time
}

// DiscoverOutput bundles the generated TestPlan and any static drift warnings found.
type DiscoverOutput struct {
	Plan          *contracts.TestPlan
	DriftFindings []DriftFinding
}

// Discover performs read-only contract extraction across legacy and target repositories,
// compares discovered surfaces, and synthesizes a deterministic contracts.TestPlan.
func Discover(ctx context.Context, cfg *config.Config, opts DiscoverOptions) (*DiscoverOutput, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	if strings.TrimSpace(opts.RunID) == "" {
		return nil, fmt.Errorf("run_id is required")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	legacyRoot := resolveRepoPath(opts.BaseDir, cfg.Legacy.RepoPath)
	targetRoot := resolveRepoPath(opts.BaseDir, cfg.Target.RepoPath)

	emitProgress(opts.Emitter, "ast_scan", "Extracting HTTP routes and schemas from legacy and target repositories", 15)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var openAPIRoutes []contracts.HTTPRoute
	if (cfg.Discovery.Strategy == "openapi" || cfg.Discovery.Strategy == "hybrid") && strings.TrimSpace(cfg.Discovery.OpenAPIPath) != "" {
		specPath := resolveAgainst(opts.BaseDir, legacyRoot, cfg.Discovery.OpenAPIPath)
		if _, err := os.Stat(specPath); err == nil {
			routes, err := openapi.ParseFile(legacyRoot, specPath)
			if err != nil {
				return nil, fmt.Errorf("parse legacy openapi %q: %w", cfg.Discovery.OpenAPIPath, err)
			}
			openAPIRoutes = routes
		}
	}

	var legacySrc, targetSrc *source.DiscoveryResult
	if cfg.Discovery.Strategy == "treesitter" || cfg.Discovery.Strategy == "hybrid" {
		var err error
		legacySrc, err = source.ParseRepo(legacyRoot, cfg.Legacy.Language, cfg.Discovery.IncludePaths, cfg.Discovery.ExcludePaths)
		if err != nil {
			return nil, fmt.Errorf("parse legacy source: %w", err)
		}
		targetSrc, err = source.ParseRepo(targetRoot, cfg.Target.Language, cfg.Discovery.IncludePaths, cfg.Discovery.ExcludePaths)
		if err != nil {
			return nil, fmt.Errorf("parse target source: %w", err)
		}
	} else {
		legacySrc = &source.DiscoveryResult{}
		targetSrc = &source.DiscoveryResult{}
	}

	legacyMerged := mergeRouteSets(openAPIRoutes, legacySrc.HTTPRoutes)
	mergedRoutes := mergeRouteSets(legacyMerged, targetSrc.HTTPRoutes)

	if len(mergedRoutes) == 0 {
		return nil, ErrZeroContracts
	}

	emitProgress(opts.Emitter, "db_iac_scan", "Inspecting SQL migrations, Terraform IaC, and Compose environment variables", 45)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	legacyTables, err := sql.ParseDir(legacyRoot, resolveSQLDir(opts.BaseDir, legacyRoot, cfg.Legacy.Database.MigrationsDir))
	if err != nil {
		return nil, fmt.Errorf("parse legacy sql: %w", err)
	}
	targetTables, err := sql.ParseDir(targetRoot, resolveSQLDir(opts.BaseDir, targetRoot, cfg.Target.Database.MigrationsDir))
	if err != nil {
		return nil, fmt.Errorf("parse target sql: %w", err)
	}
	allTables := mergeSortedStrings(legacyTables, targetTables)

	legacyIAC, err := iac.ParseRepo(legacyRoot, "", nil)
	if err != nil {
		return nil, fmt.Errorf("parse legacy iac: %w", err)
	}
	targetTFDir := ""
	if cfg.Target.Terraform.Enabled {
		targetTFDir = resolveSQLDir(opts.BaseDir, targetRoot, cfg.Target.Terraform.Dir)
	}
	targetIAC, err := iac.ParseRepo(targetRoot, targetTFDir, cfg.Target.Terraform.VarFiles)
	if err != nil {
		return nil, fmt.Errorf("parse target iac: %w", err)
	}

	allEnvs := mergeSortedStrings(
		mergeSortedStrings(legacySrc.EnvVars, legacyIAC.EnvVars),
		mergeSortedStrings(targetSrc.EnvVars, targetIAC.EnvVars),
	)

	emitProgress(opts.Emitter, "drift_analysis", "Cross-checking legacy and target structural contracts", 70)

	drifts := detectStructuralDrift(legacyMerged, targetSrc.HTTPRoutes, legacyTables, targetTables, cfg.Discovery.Strategy)
	for _, df := range drifts {
		emitLog(opts.Emitter, "warn", "worker", fmt.Sprintf("structural drift [%s] %s: %s", df.Kind, df.Resource, df.Detail))
	}

	emitProgress(opts.Emitter, "test_plan_synthesis", "Synthesizing deterministic test-plan cases and side-effect probes", 90)

	awsRes := targetIAC.AWSResources
	if awsRes.SQSQueues == nil {
		awsRes.SQSQueues = []string{}
	}
	if awsRes.S3Buckets == nil {
		awsRes.S3Buckets = []string{}
	}
	if awsRes.DynamoDBTables == nil {
		awsRes.DynamoDBTables = []string{}
	}

	resetBetween := true
	if cfg.Validation.ResetBetweenCases != nil {
		resetBetween = *cfg.Validation.ResetBetweenCases
	}
	genNeg := true
	if cfg.Discovery.GenerateNegativeCases != nil {
		genNeg = *cfg.Discovery.GenerateNegativeCases
	}

	cases := synthesizeCases(mergedRoutes, allTables, awsRes, cfg.Discovery.MaxCasesPerEndpoint, genNeg, resetBetween)
	loadScenarios := synthesizeLoadScenarios(mergedRoutes, cfg)

	seedFiles := make([]string, len(cfg.Validation.SeedSQL))
	copy(seedFiles, cfg.Validation.SeedSQL)

	plan := &contracts.TestPlan{
		SchemaVersion: contracts.SchemaVersion,
		RunID:         opts.RunID,
		GeneratedAt:   nowFn().UTC(),
		SourceContracts: contracts.SourceContracts{
			HTTPRoutes:     mergedRoutes,
			PostgresTables: allTables,
			AWSResources:   awsRes,
			EnvVars:        allEnvs,
		},
		Seed: contracts.SeedConfig{
			SQLFiles:          seedFiles,
			ResetBetweenCases: resetBetween,
		},
		Cases:         cases,
		LoadScenarios: loadScenarios,
	}

	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("validate synthesized test-plan: %w", err)
	}

	return &DiscoverOutput{
		Plan:          plan,
		DriftFindings: drifts,
	}, nil
}

func resolveRepoPath(baseDir, repoPath string) string {
	if filepath.IsAbs(repoPath) || baseDir == "" {
		return filepath.Clean(repoPath)
	}
	return filepath.Clean(filepath.Join(baseDir, repoPath))
}

// resolveAgainst handles paths from config.yaml that may be written relative to BaseDir (root) or relative to repoRoot.
func resolveAgainst(baseDir, repoRoot, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if baseDir != "" {
		candidate := filepath.Join(baseDir, p)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return filepath.Join(repoRoot, p)
}

func resolveSQLDir(baseDir, repoRoot, dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	if baseDir != "" {
		candidate := filepath.Join(baseDir, dir)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return filepath.Join(repoRoot, dir)
}

func mergeRouteSets(primary, secondary []contracts.HTTPRoute) []contracts.HTTPRoute {
	byKey := make(map[string]contracts.HTTPRoute)
	order := func(r contracts.HTTPRoute) string {
		return r.Method + " " + r.Path
	}

	addRoute := func(r contracts.HTTPRoute) {
		k := order(r)
		ex, exists := byKey[k]
		if !exists {
			byKey[k] = r
			return
		}
		if ex.SourceOrigin != r.SourceOrigin {
			ex.SourceOrigin = "both"
		}
		if ex.RequestSchema == nil && r.RequestSchema != nil {
			ex.RequestSchema = r.RequestSchema
		}
		ex.ResponseStatuses = mergeIntSlices(ex.ResponseStatuses, r.ResponseStatuses)
		byKey[k] = ex
	}

	for _, r := range primary {
		addRoute(r)
	}
	for _, r := range secondary {
		addRoute(r)
	}

	out := make([]contracts.HTTPRoute, 0, len(byKey))
	for _, r := range byKey {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path == out[j].Path {
			return out[i].Method < out[j].Method
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func detectStructuralDrift(legacyRoutes, targetRoutes []contracts.HTTPRoute, legacyTables, targetTables []string, strategy string) []DriftFinding {
	var findings []DriftFinding
	if strategy == "treesitter" || strategy == "hybrid" {
		targetSet := make(map[string]struct{}, len(targetRoutes))
		for _, r := range targetRoutes {
			targetSet[r.Method+" "+r.Path] = struct{}{}
		}
		legacySet := make(map[string]struct{}, len(legacyRoutes))
		for _, r := range legacyRoutes {
			k := r.Method + " " + r.Path
			legacySet[k] = struct{}{}
			if _, ok := targetSet[k]; !ok {
				findings = append(findings, DriftFinding{
					Kind:     "missing_in_target",
					Resource: k,
					Detail:   "endpoint present in legacy contracts was not discovered in target source",
				})
			}
		}
		for _, r := range targetRoutes {
			k := r.Method + " " + r.Path
			if _, ok := legacySet[k]; !ok {
				findings = append(findings, DriftFinding{
					Kind:     "extra_in_target",
					Resource: k,
					Detail:   "endpoint discovered in target source has no counterpart in legacy contracts",
				})
			}
		}
	}

	targetTableSet := make(map[string]struct{}, len(targetTables))
	for _, tbl := range targetTables {
		targetTableSet[tbl] = struct{}{}
	}
	for _, tbl := range legacyTables {
		if _, ok := targetTableSet[tbl]; !ok {
			findings = append(findings, DriftFinding{
				Kind:     "missing_table_in_target",
				Resource: tbl,
				Detail:   "PostgreSQL table present in legacy migrations was not found in target migrations",
			})
		}
	}

	return findings
}

func synthesizeCases(routes []contracts.HTTPRoute, tables []string, aws contracts.AWSResources, maxPerEndpoint int, generateNegative, resetBetween bool) []contracts.TestCase {
	if maxPerEndpoint <= 0 {
		maxPerEndpoint = 1
	}

	var cases []contracts.TestCase
	seq := 1
	nextID := func() string {
		id := fmt.Sprintf("TC-%03d", seq)
		seq++
		return id
	}

	for _, r := range routes {
		countForRoute := 0
		isMutation := r.Method == "POST" || r.Method == "PUT" || r.Method == "PATCH" || r.Method == "DELETE"
		resolvedPath := materializePathParams(r.Path, "ord-seed-001")

		headers := map[string]string{"Accept": "application/json"}
		var body any
		if r.Method == "POST" || r.Method == "PUT" || r.Method == "PATCH" {
			headers["Content-Type"] = "application/json"
			if r.Method == "POST" {
				headers["X-Idempotency-Key"] = fmt.Sprintf("idem-%03d", seq)
			}
			body = buildPayloadFromSchema(r.RequestSchema, false)
		}

		probes := contracts.SideEffectProbes{
			PostgresTables: cloneOrEmpty(tables),
			SQSQueues:      []string{},
			S3Buckets:      []string{},
			DynamoDBTables: []string{},
		}
		weight := 1.0
		if isMutation {
			weight = 2.0
			probes.SQSQueues = cloneOrEmpty(aws.SQSQueues)
			probes.S3Buckets = cloneOrEmpty(aws.S3Buckets)
			probes.DynamoDBTables = cloneOrEmpty(aws.DynamoDBTables)
		}

		cases = append(cases, contracts.TestCase{
			ID:               nextID(),
			Name:             fmt.Sprintf("%s %s parity check", r.Method, r.Path),
			Blocking:         true,
			Weight:           weight,
			ResetStateBefore: resetBetween,
			Request: contracts.HTTPRequestSpec{
				Method:  r.Method,
				Path:    resolvedPath,
				Headers: headers,
				Query:   map[string]string{},
				Body:    body,
			},
			SideEffectProbes: probes,
		})
		countForRoute++

		if generateNegative && countForRoute < maxPerEndpoint {
			if r.Method == "POST" || r.Method == "PUT" || r.Method == "PATCH" {
				negBody := buildPayloadFromSchema(r.RequestSchema, true)
				cases = append(cases, contracts.TestCase{
					ID:               nextID(),
					Name:             fmt.Sprintf("%s %s negative validation parity check", r.Method, r.Path),
					Blocking:         true,
					Weight:           1.0,
					ResetStateBefore: resetBetween,
					Request: contracts.HTTPRequestSpec{
						Method:  r.Method,
						Path:    resolvedPath,
						Headers: map[string]string{"Content-Type": "application/json"},
						Query:   map[string]string{},
						Body:    negBody,
					},
					SideEffectProbes: contracts.SideEffectProbes{
						PostgresTables: cloneOrEmpty(tables),
						SQSQueues:      cloneOrEmpty(aws.SQSQueues),
						S3Buckets:      []string{},
						DynamoDBTables: cloneOrEmpty(aws.DynamoDBTables),
					},
				})
			} else if r.Method == "GET" && pathParamPlaceholderRe.MatchString(r.Path) {
				notFoundPath := materializePathParams(r.Path, "nonexistent-999")
				cases = append(cases, contracts.TestCase{
					ID:               nextID(),
					Name:             fmt.Sprintf("%s %s not-found parity check", r.Method, r.Path),
					Blocking:         true,
					Weight:           1.0,
					ResetStateBefore: resetBetween,
					Request: contracts.HTTPRequestSpec{
						Method:  "GET",
						Path:    notFoundPath,
						Headers: map[string]string{"Accept": "application/json"},
						Query:   map[string]string{},
						Body:    nil,
					},
					SideEffectProbes: contracts.SideEffectProbes{
						PostgresTables: []string{},
						SQSQueues:      []string{},
						S3Buckets:      []string{},
						DynamoDBTables: []string{},
					},
				})
			}
		}
	}

	return cases
}

func synthesizeLoadScenarios(routes []contracts.HTTPRoute, cfg *config.Config) []contracts.LoadScenario {
	if cfg.Validation.LoadProfile.Enabled == nil || !*cfg.Validation.LoadProfile.Enabled {
		return []contracts.LoadScenario{}
	}
	duration := cfg.Validation.LoadProfile.DurationSeconds
	if duration < 1 {
		duration = 15
	}
	concurrency := cfg.Validation.LoadProfile.Concurrency
	if concurrency < 1 {
		concurrency = 10
	}

	scenarios := make([]contracts.LoadScenario, 0, 3)
	for _, r := range routes {
		if r.Method != "GET" {
			continue
		}
		scenarios = append(scenarios, contracts.LoadScenario{
			ID:              fmt.Sprintf("LOAD-%03d", len(scenarios)+1),
			Method:          "GET",
			Path:            materializePathParams(r.Path, "ord-seed-001"),
			Headers:         map[string]string{"Accept": "application/json"},
			Body:            nil,
			DurationSeconds: duration,
			Concurrency:     concurrency,
		})
		if len(scenarios) >= 3 {
			break
		}
	}
	return scenarios
}

func materializePathParams(path, value string) string {
	return pathParamPlaceholderRe.ReplaceAllString(path, value)
}

func buildPayloadFromSchema(schema map[string]any, emptyInvalid bool) any {
	if schema == nil {
		if emptyInvalid {
			return map[string]any{}
		}
		return map[string]any{"sample": "value"}
	}

	if ex, ok := schema["example"]; ok && !emptyInvalid {
		return ex
	}
	if enumList, ok := schema["enum"].([]any); ok && len(enumList) > 0 && !emptyInvalid {
		return enumList[0]
	}

	typ, _ := schema["type"].(string)
	switch typ {
	case "array":
		if emptyInvalid {
			return []any{}
		}
		itemSchema, _ := schema["items"].(map[string]any)
		return []any{buildPayloadFromSchema(itemSchema, false)}
	case "integer":
		return 1
	case "number":
		return 10.0
	case "boolean":
		return true
	case "string":
		if emptyInvalid {
			return ""
		}
		return "sample"
	default:
		props, ok := schema["properties"].(map[string]any)
		if !ok || len(props) == 0 {
			return map[string]any{}
		}
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		obj := make(map[string]any, len(keys))
		for _, k := range keys {
			propSchema, _ := props[k].(map[string]any)
			propType, _ := propSchema["type"].(string)
			if emptyInvalid && propType == "array" {
				obj[k] = []any{}
				continue
			}
			if emptyInvalid && len(keys) == 1 {
				obj[k] = ""
				continue
			}
			obj[k] = buildPayloadFromSchema(propSchema, false)
		}
		return obj
	}
}

func mergeSortedStrings(a, b []string) []string {
	set := make(map[string]struct{}, len(a)+len(b))
	for _, s := range a {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	for _, s := range b {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func mergeIntSlices(a, b []int) []int {
	set := make(map[int]struct{}, len(a)+len(b))
	for _, v := range a {
		set[v] = struct{}{}
	}
	for _, v := range b {
		set[v] = struct{}{}
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func cloneOrEmpty(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func emitProgress(em *ipc.Emitter, stage, msg string, pct int) {
	if em != nil {
		_ = em.EmitProgress(stage, msg, pct)
	}
}

func emitLog(em *ipc.Emitter, level, source, line string) {
	if em != nil {
		_ = em.EmitLog(level, source, line)
	}
}
