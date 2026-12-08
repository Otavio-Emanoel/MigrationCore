package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	projectNameRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

	validLanguages = map[string]struct{}{
		"java": {}, "go": {}, "typescript": {}, "php": {}, "python": {},
	}
	validBuildModes = map[string]struct{}{
		"dockerfile": {}, "compose": {},
	}
	validDiscoveryStrategies = map[string]struct{}{
		"openapi": {}, "treesitter": {}, "hybrid": {},
	}
	validLocalStackServices = map[string]struct{}{
		"sqs": {}, "s3": {}, "dynamodb": {}, "sns": {},
	}
	validWeightDimensions = map[string]struct{}{
		"http": {}, "postgres": {}, "sqs": {}, "s3": {}, "dynamodb": {}, "latency": {},
	}
	validAIProviders = map[string]struct{}{
		"claude-code": {}, "antigravity": {}, "gemini-cli": {}, "codex": {}, "custom": {},
	}
	protectedPathPrefixes = []string{
		"config.yaml",
		".git",
		".migrationcore",
	}
	shellMetachars = []string{";", "&&", "||", "|", "`", "$(", ">", "<", "\n", "\r"}
)

// FieldError describes a single validation failure on a configuration field.
type FieldError struct {
	Field   string
	Message string
}

// ValidationErrors aggregates all field validation failures found in config.yaml.
type ValidationErrors struct {
	Errors []FieldError
}

func (e *ValidationErrors) Error() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "config validation failed (%d error(s)):", len(e.Errors))
	for _, fe := range e.Errors {
		fmt.Fprintf(&sb, "\n  - %s: %s", fe.Field, fe.Message)
	}
	return sb.String()
}

func (e *ValidationErrors) add(field, msg string) {
	e.Errors = append(e.Errors, FieldError{Field: field, Message: msg})
}

type validateOptions struct {
	checkFilesystem bool
	baseDir         string
}

// ValidateOption customizes configuration validation behavior.
type ValidateOption func(*validateOptions)

// WithFilesystemCheck enables verification that legacy.repo_path and target.repo_path exist
// on disk and that target.repo_path is a Git repository.
func WithFilesystemCheck(baseDir string) ValidateOption {
	return func(o *validateOptions) {
		o.checkFilesystem = true
		o.baseDir = baseDir
	}
}

// Validate enforces all schema, security, and range invariants on the Config.
func (c *Config) Validate(opts ...ValidateOption) error {
	var opt validateOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&opt)
		}
	}

	errs := &ValidationErrors{}

	if c.SchemaVersion != SupportedSchemaVersion {
		errs.add("schema_version", fmt.Sprintf("must be %q, got %q", SupportedSchemaVersion, c.SchemaVersion))
	}

	if !projectNameRegexp.MatchString(c.Project.Name) {
		errs.add("project.name", "must match ^[a-z0-9][a-z0-9-]{1,62}$")
	}

	validateRepoCommon(errs, "legacy", c.Legacy.RepoPath, c.Legacy.Language, c.Legacy.BuildMode, c.Legacy.InternalPort)
	for i, ec := range c.Legacy.ExtraContainers {
		if strings.TrimSpace(ec.Name) == "" {
			errs.add(fmt.Sprintf("legacy.extra_containers[%d].name", i), "must not be empty")
		}
		if strings.TrimSpace(ec.Image) == "" {
			errs.add(fmt.Sprintf("legacy.extra_containers[%d].image", i), "must not be empty")
		}
		if ec.InternalPort < 1 || ec.InternalPort > 65535 {
			errs.add(fmt.Sprintf("legacy.extra_containers[%d].internal_port", i), "must be between 1 and 65535")
		}
	}

	validateRepoCommon(errs, "target", c.Target.RepoPath, c.Target.Language, c.Target.BuildMode, c.Target.InternalPort)
	if containsShellMetachar(c.Target.CompileGateCommand) {
		errs.add("target.compile_gate_command", "must not contain shell metacharacters (;, &&, ||, |, `, $(, >, <)")
	}
	if c.Target.Terraform.Enabled && strings.TrimSpace(c.Target.Terraform.Dir) == "" {
		errs.add("target.terraform.dir", "must not be empty when target.terraform.enabled is true")
	}

	if opt.checkFilesystem {
		validateFilesystemPaths(errs, opt.baseDir, c.Legacy.RepoPath, c.Target.RepoPath)
	}

	if _, ok := validDiscoveryStrategies[c.Discovery.Strategy]; !ok {
		errs.add("discovery.strategy", "must be one of: openapi, treesitter, hybrid")
	}
	if c.Discovery.MaxCasesPerEndpoint < 1 {
		errs.add("discovery.max_cases_per_endpoint", "must be >= 1")
	}

	if c.Infrastructure.ContainerLimits.MemoryMB < 256 || c.Infrastructure.ContainerLimits.MemoryMB > 16384 {
		errs.add("infrastructure.container_limits.memory_mb", "must be between 256 and 16384")
	}
	if c.Infrastructure.ContainerLimits.CPUs <= 0 {
		errs.add("infrastructure.container_limits.cpus", "must be > 0")
	}
	if c.Infrastructure.ContainerLimits.PIDsLimit < 16 {
		errs.add("infrastructure.container_limits.pids_limit", "must be >= 16")
	}
	if c.Infrastructure.LocalStack.Enabled != nil && *c.Infrastructure.LocalStack.Enabled {
		if len(c.Infrastructure.LocalStack.Services) == 0 {
			errs.add("infrastructure.localstack.services", "must specify at least one LocalStack service when enabled")
		}
		for i, svc := range c.Infrastructure.LocalStack.Services {
			if _, ok := validLocalStackServices[svc]; !ok {
				errs.add(fmt.Sprintf("infrastructure.localstack.services[%d]", i), fmt.Sprintf("unsupported service %q (allowed: sqs, s3, dynamodb, sns)", svc))
			}
		}
		if strings.TrimSpace(c.Infrastructure.LocalStack.Region) == "" {
			errs.add("infrastructure.localstack.region", "must not be empty")
		}
		if c.Infrastructure.LocalStack.StartupTimeoutSeconds <= 0 {
			errs.add("infrastructure.localstack.startup_timeout_seconds", "must be > 0")
		}
	}

	if c.Validation.ParallelWorkers < 1 {
		errs.add("validation.parallel_workers", "must be >= 1")
	}
	if c.Validation.RequestTimeoutMS <= 0 {
		errs.add("validation.request_timeout_ms", "must be > 0")
	}
	if c.Validation.GlobalTimeoutSeconds <= 0 {
		errs.add("validation.global_timeout_seconds", "must be > 0")
	}
	if c.Validation.SideEffectSettleMS != nil && (*c.Validation.SideEffectSettleMS < 0 || *c.Validation.SideEffectSettleMS > 10000) {
		errs.add("validation.side_effect_settle_ms", "must be between 0 and 10000")
	}
	if c.Validation.LoadProfile.Enabled != nil && *c.Validation.LoadProfile.Enabled {
		if c.Validation.LoadProfile.DurationSeconds < 1 {
			errs.add("validation.load_profile.duration_seconds", "must be >= 1")
		}
		if c.Validation.LoadProfile.Concurrency < 1 {
			errs.add("validation.load_profile.concurrency", "must be >= 1")
		}
		if c.Validation.LoadProfile.MaxP95RegressionPct < 0 {
			errs.add("validation.load_profile.max_p95_regression_pct", "must be >= 0")
		}
		if c.Validation.LoadProfile.MaxErrorRatePct < 0 || c.Validation.LoadProfile.MaxErrorRatePct > 100 {
			errs.add("validation.load_profile.max_error_rate_pct", "must be between 0 and 100")
		}
	}

	if c.Normalization.FloatEpsilon != nil && *c.Normalization.FloatEpsilon < 0 {
		errs.add("normalization.float_epsilon", "must be >= 0")
	}
	if c.Normalization.TimestampTolerance != nil && *c.Normalization.TimestampTolerance < 0 {
		errs.add("normalization.timestamp_tolerance_ms", "must be >= 0")
	}
	for i, rs := range c.Normalization.RegexScrubbers {
		if strings.TrimSpace(rs.Pattern) == "" {
			errs.add(fmt.Sprintf("normalization.regex_scrubbers[%d].pattern", i), "must not be empty")
			continue
		}
		if _, err := regexp.Compile(rs.Pattern); err != nil {
			errs.add(fmt.Sprintf("normalization.regex_scrubbers[%d].pattern", i), fmt.Sprintf("invalid regexp: %v", err))
		}
	}

	if c.ParityScore.MinScore != nil && (*c.ParityScore.MinScore < 0 || *c.ParityScore.MinScore > 100) {
		errs.add("parity_score.min_score", "must be between 0 and 100")
	}
	validateWeights(errs, c.ParityScore.Weights)

	if _, ok := validAIProviders[c.AI.Provider]; !ok {
		errs.add("ai.provider", "must be one of: claude-code, antigravity, gemini-cli, codex, custom")
	}
	if c.AI.TimeoutSeconds <= 0 {
		errs.add("ai.timeout_seconds", "must be > 0")
	}
	if c.AI.MaxHealingAttempts != nil && (*c.AI.MaxHealingAttempts < 0 || *c.AI.MaxHealingAttempts > 10) {
		errs.add("ai.max_healing_attempts", "must be between 0 and 10")
	}
	if c.AI.Provider == "custom" {
		if strings.TrimSpace(c.AI.Custom.Command) == "" {
			errs.add("ai.custom.command", "must not be empty when ai.provider is custom")
		} else if containsShellMetachar(c.AI.Custom.Command) {
			errs.add("ai.custom.command", "must not contain shell metacharacters")
		}
		for i, arg := range c.AI.Custom.Args {
			if containsShellMetachar(arg) {
				errs.add(fmt.Sprintf("ai.custom.args[%d]", i), "must not contain shell metacharacters")
			}
		}
	}

	if c.Security.MaxFilesModified < 1 || c.Security.MaxFilesModified > 50 {
		errs.add("security.max_files_modified", "must be between 1 and 50")
	}
	if c.Security.MaxDiffLines < 10 || c.Security.MaxDiffLines > 5000 {
		errs.add("security.max_diff_lines", "must be between 10 and 5000")
	}
	for i, pat := range c.Security.CustomRedactPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			errs.add(fmt.Sprintf("security.custom_redact_patterns[%d]", i), fmt.Sprintf("invalid regexp: %v", err))
		}
	}
	validatePathPatterns(errs, "security.allowed_paths", c.Security.AllowedPaths, true)
	validatePathPatterns(errs, "security.forbidden_paths", c.Security.ForbiddenPaths, false)

	if strings.TrimSpace(c.Server.Host) == "" {
		errs.add("server.host", "must not be empty")
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		errs.add("server.port", "must be between 1 and 65535")
	}
	if c.Server.RetentionMaxRuns < 1 {
		errs.add("server.retention_max_runs", "must be >= 1")
	}

	if len(errs.Errors) > 0 {
		return errs
	}
	return nil
}

func validateRepoCommon(errs *ValidationErrors, prefix, repoPath, lang, buildMode string, port int) {
	if strings.TrimSpace(repoPath) == "" {
		errs.add(prefix+".repo_path", "must not be empty")
	}
	if _, ok := validLanguages[lang]; !ok {
		errs.add(prefix+".language", "must be one of: java, go, typescript, php, python")
	}
	if _, ok := validBuildModes[buildMode]; !ok {
		errs.add(prefix+".build_mode", "must be one of: dockerfile, compose")
	}
	if port < 1 || port > 65535 {
		errs.add(prefix+".internal_port", "must be between 1 and 65535")
	}
}

func validateWeights(errs *ValidationErrors, weights map[string]float64) {
	if len(weights) == 0 {
		errs.add("parity_score.weights", "must define dimension weights summing to 1.0")
		return
	}
	var sum float64
	for dim, w := range weights {
		if _, ok := validWeightDimensions[dim]; !ok {
			errs.add("parity_score.weights."+dim, "unknown dimension (allowed: http, postgres, sqs, s3, dynamodb, latency)")
			continue
		}
		if w < 0 {
			errs.add("parity_score.weights."+dim, "must be >= 0")
			continue
		}
		sum += w
	}
	if math.Abs(sum-1.0) > 0.001 {
		errs.add("parity_score.weights", fmt.Sprintf("weights must sum to 1.0 (+/- 0.001), got %.4f", sum))
	}
}

func validatePathPatterns(errs *ValidationErrors, field string, patterns []string, rejectProtected bool) {
	for i, p := range patterns {
		cleaned := filepath.ToSlash(strings.TrimSpace(p))
		if cleaned == "" {
			errs.add(fmt.Sprintf("%s[%d]", field, i), "must not be empty")
			continue
		}
		if strings.HasPrefix(cleaned, "/") || containsDotDotSegment(cleaned) {
			errs.add(fmt.Sprintf("%s[%d]", field, i), "must be a relative path without '..'")
		}
		if rejectProtected {
			for _, prot := range protectedPathPrefixes {
				if cleaned == prot || strings.HasPrefix(cleaned, prot+"/") {
					errs.add(fmt.Sprintf("%s[%d]", field, i), fmt.Sprintf("protected path %q cannot be in allowed_paths", p))
				}
			}
		}
	}
}

func containsDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func containsShellMetachar(s string) bool {
	for _, tok := range shellMetachars {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func validateFilesystemPaths(errs *ValidationErrors, baseDir, legacyPath, targetPath string) {
	resolve := func(p string) string {
		if filepath.IsAbs(p) || baseDir == "" {
			return p
		}
		return filepath.Join(baseDir, p)
	}

	if strings.TrimSpace(legacyPath) != "" {
		lp := resolve(legacyPath)
		info, err := os.Stat(lp)
		if err != nil || !info.IsDir() {
			errs.add("legacy.repo_path", fmt.Sprintf("directory does not exist: %s", lp))
		}
	}
	if strings.TrimSpace(targetPath) != "" {
		tp := resolve(targetPath)
		info, err := os.Stat(tp)
		if err != nil || !info.IsDir() {
			errs.add("target.repo_path", fmt.Sprintf("directory does not exist: %s", tp))
			return
		}
		if _, err := os.Stat(filepath.Join(tp, ".git")); err != nil {
			errs.add("target.repo_path", fmt.Sprintf("must be a git repository (.git not found in %s)", tp))
		}
	}
}
