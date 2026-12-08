package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

// SupportedSchemaVersion is the only schema_version accepted by this engine.
const SupportedSchemaVersion = "1.0"

// Config mirrors the root config.yaml specification in docs/03-data-contracts.md.
type Config struct {
	SchemaVersion  string               `yaml:"schema_version" json:"schema_version"`
	Project        ProjectConfig        `yaml:"project" json:"project"`
	Legacy         LegacyConfig         `yaml:"legacy" json:"legacy"`
	Target         TargetConfig         `yaml:"target" json:"target"`
	Discovery      DiscoveryConfig      `yaml:"discovery" json:"discovery"`
	Infrastructure InfrastructureConfig `yaml:"infrastructure" json:"infrastructure"`
	Validation     ValidationConfig     `yaml:"validation" json:"validation"`
	Normalization  NormalizationConfig  `yaml:"normalization" json:"normalization"`
	ParityScore    ParityScoreConfig    `yaml:"parity_score" json:"parity_score"`
	AI             AIConfig             `yaml:"ai" json:"ai"`
	Security       SecurityConfig       `yaml:"security" json:"security"`
	Server         ServerConfig         `yaml:"server" json:"server"`
}

// ProjectConfig identifies the migration project.
type ProjectConfig struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
}

// LegacyConfig defines the read-only source microservice and its dependencies.
type LegacyConfig struct {
	RepoPath        string                 `yaml:"repo_path" json:"repo_path"`
	Language        string                 `yaml:"language" json:"language"`
	Framework       string                 `yaml:"framework" json:"framework"`
	BuildMode       string                 `yaml:"build_mode" json:"build_mode"`
	Dockerfile      string                 `yaml:"dockerfile" json:"dockerfile"`
	ContextDir      string                 `yaml:"context_dir" json:"context_dir"`
	InternalPort    int                    `yaml:"internal_port" json:"internal_port"`
	Healthcheck     HealthcheckConfig      `yaml:"healthcheck" json:"healthcheck"`
	Env             map[string]string      `yaml:"env" json:"env"`
	Database        DatabaseConfig         `yaml:"database" json:"database"`
	ExtraContainers []ExtraContainerConfig `yaml:"extra_containers" json:"extra_containers"`
}

// TargetConfig defines the migrated microservice, compile gate, and Terraform IaC.
type TargetConfig struct {
	RepoPath           string            `yaml:"repo_path" json:"repo_path"`
	Language           string            `yaml:"language" json:"language"`
	Framework          string            `yaml:"framework" json:"framework"`
	BuildMode          string            `yaml:"build_mode" json:"build_mode"`
	Dockerfile         string            `yaml:"dockerfile" json:"dockerfile"`
	ContextDir         string            `yaml:"context_dir" json:"context_dir"`
	InternalPort       int               `yaml:"internal_port" json:"internal_port"`
	CompileGateCommand string            `yaml:"compile_gate_command" json:"compile_gate_command"`
	Healthcheck        HealthcheckConfig `yaml:"healthcheck" json:"healthcheck"`
	Env                map[string]string `yaml:"env" json:"env"`
	Database           DatabaseConfig    `yaml:"database" json:"database"`
	Terraform          TerraformConfig   `yaml:"terraform" json:"terraform"`
}

// HealthcheckConfig defines HTTP readiness probing inside twin Docker networks.
type HealthcheckConfig struct {
	Path           string `yaml:"path" json:"path"`
	ExpectedStatus int    `yaml:"expected_status" json:"expected_status"`
	IntervalMS     int    `yaml:"interval_ms" json:"interval_ms"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
}

// DatabaseConfig defines the PostgreSQL twin container settings.
type DatabaseConfig struct {
	Engine        string `yaml:"engine" json:"engine"`
	Image         string `yaml:"image" json:"image"`
	DBName        string `yaml:"db_name" json:"db_name"`
	User          string `yaml:"user" json:"user"`
	Password      string `yaml:"password" json:"password"`
	EnvURLVar     string `yaml:"env_url_var" json:"env_url_var"`
	MigrationsDir string `yaml:"migrations_dir" json:"migrations_dir"`
}

// ExtraContainerConfig defines auxiliary containers needed only by the legacy twin.
type ExtraContainerConfig struct {
	Name         string `yaml:"name" json:"name"`
	Image        string `yaml:"image" json:"image"`
	InternalPort int    `yaml:"internal_port" json:"internal_port"`
	EnvURLVar    string `yaml:"env_url_var" json:"env_url_var"`
}

// TerraformConfig configures tflocal provisioning for the target twin.
type TerraformConfig struct {
	Enabled          bool              `yaml:"enabled" json:"enabled"`
	Dir              string            `yaml:"dir" json:"dir"`
	VarFiles         []string          `yaml:"var_files" json:"var_files"`
	EnvOutputMapping map[string]string `yaml:"env_output_mapping" json:"env_output_mapping"`
}

// DiscoveryConfig controls static contract discovery in workers/.
type DiscoveryConfig struct {
	Strategy              string   `yaml:"strategy" json:"strategy"`
	OpenAPIPath           string   `yaml:"openapi_path" json:"openapi_path"`
	IncludePaths          []string `yaml:"include_paths" json:"include_paths"`
	ExcludePaths          []string `yaml:"exclude_paths" json:"exclude_paths"`
	MaxCasesPerEndpoint   int      `yaml:"max_cases_per_endpoint" json:"max_cases_per_endpoint"`
	GenerateNegativeCases *bool    `yaml:"generate_negative_cases" json:"generate_negative_cases"`
}

// InfrastructureConfig defines Docker limits and LocalStack Community settings.
type InfrastructureConfig struct {
	DockerNetworkPrefix string                `yaml:"docker_network_prefix" json:"docker_network_prefix"`
	ContainerLimits     ContainerLimitsConfig `yaml:"container_limits" json:"container_limits"`
	LocalStack          LocalStackConfig      `yaml:"localstack" json:"localstack"`
}

// ContainerLimitsConfig bounds CPU, RAM, and PIDs per managed container.
type ContainerLimitsConfig struct {
	MemoryMB  int     `yaml:"memory_mb" json:"memory_mb"`
	CPUs      float64 `yaml:"cpus" json:"cpus"`
	PIDsLimit int     `yaml:"pids_limit" json:"pids_limit"`
}

// LocalStackConfig defines the ephemeral AWS emulator settings.
type LocalStackConfig struct {
	Enabled               *bool    `yaml:"enabled" json:"enabled"`
	Image                 string   `yaml:"image" json:"image"`
	Services              []string `yaml:"services" json:"services"`
	Region                string   `yaml:"region" json:"region"`
	StartupTimeoutSeconds int      `yaml:"startup_timeout_seconds" json:"startup_timeout_seconds"`
}

// ValidationConfig controls differential replay and load profiling.
type ValidationConfig struct {
	ParallelWorkers      int               `yaml:"parallel_workers" json:"parallel_workers"`
	RequestTimeoutMS     int               `yaml:"request_timeout_ms" json:"request_timeout_ms"`
	GlobalTimeoutSeconds int               `yaml:"global_timeout_seconds" json:"global_timeout_seconds"`
	SeedSQL              []string          `yaml:"seed_sql" json:"seed_sql"`
	ResetBetweenCases    *bool             `yaml:"reset_between_cases" json:"reset_between_cases"`
	SideEffectSettleMS   *int              `yaml:"side_effect_settle_ms" json:"side_effect_settle_ms"`
	LoadProfile          LoadProfileConfig `yaml:"load_profile" json:"load_profile"`
}

// LoadProfileConfig defines concurrent latency regression checks.
type LoadProfileConfig struct {
	Enabled             *bool   `yaml:"enabled" json:"enabled"`
	DurationSeconds     int     `yaml:"duration_seconds" json:"duration_seconds"`
	Concurrency         int     `yaml:"concurrency" json:"concurrency"`
	MaxP95RegressionPct float64 `yaml:"max_p95_regression_pct" json:"max_p95_regression_pct"`
	MaxErrorRatePct     float64 `yaml:"max_error_rate_pct" json:"max_error_rate_pct"`
}

// NormalizationConfig defines deterministic normalization before payload diffing.
type NormalizationConfig struct {
	IgnoreJSONPaths     []string             `yaml:"ignore_json_paths" json:"ignore_json_paths"`
	RegexScrubbers      []RegexScrubber      `yaml:"regex_scrubbers" json:"regex_scrubbers"`
	UnorderedArrayPaths []UnorderedArrayRule `yaml:"unordered_array_paths" json:"unordered_array_paths"`
	FloatEpsilon        *float64             `yaml:"float_epsilon" json:"float_epsilon"`
	TimestampTolerance  *int                 `yaml:"timestamp_tolerance_ms" json:"timestamp_tolerance_ms"`
	HeaderWhitelist     []string             `yaml:"header_whitelist" json:"header_whitelist"`
}

// RegexScrubber rewrites dynamic strings matched by Pattern into Replacement.
type RegexScrubber struct {
	Name        string `yaml:"name" json:"name"`
	Pattern     string `yaml:"pattern" json:"pattern"`
	Replacement string `yaml:"replacement" json:"replacement"`
}

// UnorderedArrayRule sorts object arrays deterministically by SortBy before comparison.
type UnorderedArrayRule struct {
	Path   string `yaml:"path" json:"path"`
	SortBy string `yaml:"sort_by" json:"sort_by"`
}

// ParityScoreConfig controls pass thresholds and dimension weights.
type ParityScoreConfig struct {
	MinScore               *float64           `yaml:"min_score" json:"min_score"`
	FailOnBlockingMismatch *bool              `yaml:"fail_on_blocking_mismatch" json:"fail_on_blocking_mismatch"`
	Weights                map[string]float64 `yaml:"weights" json:"weights"`
}

// AIConfig controls BYO-CLI headless execution and self-healing limits.
type AIConfig struct {
	Provider           string         `yaml:"provider" json:"provider"`
	Model              string         `yaml:"model" json:"model"`
	TimeoutSeconds     int            `yaml:"timeout_seconds" json:"timeout_seconds"`
	MaxHealingAttempts *int           `yaml:"max_healing_attempts" json:"max_healing_attempts"`
	HealInfraErrors    *bool          `yaml:"heal_infra_errors" json:"heal_infra_errors"`
	Custom             CustomAIConfig `yaml:"custom" json:"custom"`
}

// CustomAIConfig defines an arbitrary CLI invocation when provider == "custom".
type CustomAIConfig struct {
	Command string   `yaml:"command" json:"command"`
	Args    []string `yaml:"args" json:"args"`
}

// SecurityConfig defines path guardrails, diff limits, and secret redaction.
type SecurityConfig struct {
	AllowedPaths         []string `yaml:"allowed_paths" json:"allowed_paths"`
	ForbiddenPaths       []string `yaml:"forbidden_paths" json:"forbidden_paths"`
	MaxFilesModified     int      `yaml:"max_files_modified" json:"max_files_modified"`
	MaxDiffLines         int      `yaml:"max_diff_lines" json:"max_diff_lines"`
	RedactSecrets        *bool    `yaml:"redact_secrets" json:"redact_secrets"`
	CustomRedactPatterns []string `yaml:"custom_redact_patterns" json:"custom_redact_patterns"`
}

// ServerConfig configures the mc-server REST/SSE endpoint and local storage paths.
type ServerConfig struct {
	Host               string   `yaml:"host" json:"host"`
	Port               int      `yaml:"port" json:"port"`
	CORSAllowedOrigins []string `yaml:"cors_allowed_origins" json:"cors_allowed_origins"`
	SQLitePath         string   `yaml:"sqlite_path" json:"sqlite_path"`
	ArtifactsDir       string   `yaml:"artifacts_dir" json:"artifacts_dir"`
	WorktreesDir       string   `yaml:"worktrees_dir" json:"worktrees_dir"`
	RetentionMaxRuns   int      `yaml:"retention_max_runs" json:"retention_max_runs"`
}

// Load reads, parses, applies defaults, and validates a config.yaml file.
func Load(path string, opts ...ValidateOption) (*Config, []byte, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, "", fmt.Errorf("read config %q: %w", path, err)
	}
	cfg, hash, err := Parse(raw, opts...)
	if err != nil {
		return nil, raw, hash, err
	}
	return cfg, raw, hash, nil
}

// Parse strictly decodes YAML bytes, applies defaults, and validates the configuration.
func Parse(data []byte, opts ...ValidateOption) (*Config, string, error) {
	sum := sha256.Sum256(data)
	hash := "sha256:" + hex.EncodeToString(sum[:])

	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, hash, &ValidationErrors{
				Errors: []FieldError{{Field: "config", Message: "YAML document is empty"}},
			}
		}
		return nil, hash, fmt.Errorf("parse config yaml: %w", err)
	}

	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, hash, &ValidationErrors{
			Errors: []FieldError{{Field: "config", Message: "multiple YAML documents are not supported"}},
		}
	}

	cfg.applyDefaults()
	if err := cfg.Validate(opts...); err != nil {
		return nil, hash, err
	}
	return &cfg, hash, nil
}

func boolPtr(v bool) *bool        { return &v }
func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

func (c *Config) applyDefaults() {
	if c.SchemaVersion == "" {
		c.SchemaVersion = SupportedSchemaVersion
	}

	if c.Legacy.BuildMode == "" {
		c.Legacy.BuildMode = "dockerfile"
	}
	if c.Legacy.Dockerfile == "" {
		c.Legacy.Dockerfile = "Dockerfile"
	}
	if c.Legacy.ContextDir == "" {
		c.Legacy.ContextDir = "."
	}
	if c.Legacy.InternalPort == 0 {
		c.Legacy.InternalPort = 8080
	}
	applyHealthcheckDefaults(&c.Legacy.Healthcheck, 60)

	if c.Target.BuildMode == "" {
		c.Target.BuildMode = "dockerfile"
	}
	if c.Target.Dockerfile == "" {
		c.Target.Dockerfile = "Dockerfile"
	}
	if c.Target.ContextDir == "" {
		c.Target.ContextDir = "."
	}
	if c.Target.InternalPort == 0 {
		c.Target.InternalPort = 8080
	}
	applyHealthcheckDefaults(&c.Target.Healthcheck, 45)

	if c.Discovery.Strategy == "" {
		c.Discovery.Strategy = "hybrid"
	}
	if c.Discovery.MaxCasesPerEndpoint == 0 {
		c.Discovery.MaxCasesPerEndpoint = 5
	}
	if c.Discovery.GenerateNegativeCases == nil {
		c.Discovery.GenerateNegativeCases = boolPtr(true)
	}

	if c.Infrastructure.DockerNetworkPrefix == "" {
		c.Infrastructure.DockerNetworkPrefix = "mc"
	}
	if c.Infrastructure.ContainerLimits.MemoryMB == 0 {
		c.Infrastructure.ContainerLimits.MemoryMB = 1024
	}
	if c.Infrastructure.ContainerLimits.CPUs == 0 {
		c.Infrastructure.ContainerLimits.CPUs = 1.5
	}
	if c.Infrastructure.ContainerLimits.PIDsLimit == 0 {
		c.Infrastructure.ContainerLimits.PIDsLimit = 256
	}
	if c.Infrastructure.LocalStack.Enabled == nil {
		c.Infrastructure.LocalStack.Enabled = boolPtr(true)
	}
	if c.Infrastructure.LocalStack.Image == "" {
		c.Infrastructure.LocalStack.Image = "localstack/localstack:3.8"
	}
	if len(c.Infrastructure.LocalStack.Services) == 0 && *c.Infrastructure.LocalStack.Enabled {
		c.Infrastructure.LocalStack.Services = []string{"sqs", "s3", "dynamodb"}
	}
	if c.Infrastructure.LocalStack.Region == "" {
		c.Infrastructure.LocalStack.Region = "us-east-1"
	}
	if c.Infrastructure.LocalStack.StartupTimeoutSeconds == 0 {
		c.Infrastructure.LocalStack.StartupTimeoutSeconds = 90
	}

	if c.Validation.ParallelWorkers == 0 {
		c.Validation.ParallelWorkers = 4
	}
	if c.Validation.RequestTimeoutMS == 0 {
		c.Validation.RequestTimeoutMS = 5000
	}
	if c.Validation.GlobalTimeoutSeconds == 0 {
		c.Validation.GlobalTimeoutSeconds = 300
	}
	if c.Validation.ResetBetweenCases == nil {
		c.Validation.ResetBetweenCases = boolPtr(true)
	}
	if c.Validation.SideEffectSettleMS == nil {
		c.Validation.SideEffectSettleMS = intPtr(300)
	}
	if c.Validation.LoadProfile.Enabled == nil {
		c.Validation.LoadProfile.Enabled = boolPtr(false)
	}
	if *c.Validation.LoadProfile.Enabled {
		if c.Validation.LoadProfile.DurationSeconds == 0 {
			c.Validation.LoadProfile.DurationSeconds = 15
		}
		if c.Validation.LoadProfile.Concurrency == 0 {
			c.Validation.LoadProfile.Concurrency = 10
		}
	}

	if c.Normalization.FloatEpsilon == nil {
		c.Normalization.FloatEpsilon = floatPtr(0.0001)
	}
	if c.Normalization.TimestampTolerance == nil {
		c.Normalization.TimestampTolerance = intPtr(5000)
	}

	if c.ParityScore.MinScore == nil {
		c.ParityScore.MinScore = floatPtr(98.0)
	}
	if c.ParityScore.FailOnBlockingMismatch == nil {
		c.ParityScore.FailOnBlockingMismatch = boolPtr(true)
	}
	if len(c.ParityScore.Weights) == 0 {
		c.ParityScore.Weights = map[string]float64{
			"http":     0.40,
			"postgres": 0.25,
			"sqs":      0.15,
			"s3":       0.10,
			"dynamodb": 0.05,
			"latency":  0.05,
		}
	}

	if c.AI.TimeoutSeconds == 0 {
		c.AI.TimeoutSeconds = 180
	}
	if c.AI.MaxHealingAttempts == nil {
		c.AI.MaxHealingAttempts = intPtr(3)
	}
	if c.AI.HealInfraErrors == nil {
		c.AI.HealInfraErrors = boolPtr(true)
	}

	if c.Security.MaxFilesModified == 0 {
		c.Security.MaxFilesModified = 15
	}
	if c.Security.MaxDiffLines == 0 {
		c.Security.MaxDiffLines = 500
	}
	if c.Security.RedactSecrets == nil {
		c.Security.RedactSecrets = boolPtr(true)
	}
	if len(c.Security.ForbiddenPaths) == 0 {
		c.Security.ForbiddenPaths = []string{
			"config.yaml",
			"workers/**",
			"validations/**",
			".migrationcore/**",
			".git/**",
			".github/**",
		}
	}

	if c.Server.Host == "" {
		c.Server.Host = "127.0.0.1"
	}
	if c.Server.Port == 0 {
		c.Server.Port = 8080
	}
	if c.Server.SQLitePath == "" {
		c.Server.SQLitePath = ".migrationcore/state.db"
	}
	if c.Server.ArtifactsDir == "" {
		c.Server.ArtifactsDir = ".migrationcore/runs"
	}
	if c.Server.WorktreesDir == "" {
		c.Server.WorktreesDir = ".migrationcore/worktrees"
	}
	if c.Server.RetentionMaxRuns == 0 {
		c.Server.RetentionMaxRuns = 30
	}
}

func applyHealthcheckDefaults(hc *HealthcheckConfig, defaultTimeout int) {
	if hc.Path == "" {
		hc.Path = "/healthz"
	}
	if hc.ExpectedStatus == 0 {
		hc.ExpectedStatus = 200
	}
	if hc.IntervalMS == 0 {
		hc.IntervalMS = 500
	}
	if hc.TimeoutSeconds == 0 {
		hc.TimeoutSeconds = defaultTimeout
	}
}

// EffectiveMaxHealingAttempts returns the resolved retry limit (default 3).
func (c *Config) EffectiveMaxHealingAttempts() int {
	if c.AI.MaxHealingAttempts == nil {
		return 3
	}
	return *c.AI.MaxHealingAttempts
}

// EffectiveMinParityScore returns the resolved minimum parity score threshold.
func (c *Config) EffectiveMinParityScore() float64 {
	if c.ParityScore.MinScore == nil {
		return 98.0
	}
	return *c.ParityScore.MinScore
}

// ShouldFailOnBlockingMismatch reports whether blocking mismatches force failure regardless of score.
func (c *Config) ShouldFailOnBlockingMismatch() bool {
	if c.ParityScore.FailOnBlockingMismatch == nil {
		return true
	}
	return *c.ParityScore.FailOnBlockingMismatch
}

// ShouldHealInfraErrors reports whether target build/tflocal errors trigger self-healing.
func (c *Config) ShouldHealInfraErrors() bool {
	if c.AI.HealInfraErrors == nil {
		return true
	}
	return *c.AI.HealInfraErrors
}

// ShouldRedactSecrets reports whether secret redaction is enabled.
func (c *Config) ShouldRedactSecrets() bool {
	if c.Security.RedactSecrets == nil {
		return true
	}
	return *c.Security.RedactSecrets
}
