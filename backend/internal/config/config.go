package config

import (
	sharedcfg "github.com/migrationcore/migrationcore/shared/config"
)

// SupportedSchemaVersion is the only schema_version accepted by this engine.
const SupportedSchemaVersion = sharedcfg.SupportedSchemaVersion

type (
	Config                = sharedcfg.Config
	ProjectConfig         = sharedcfg.ProjectConfig
	LegacyConfig          = sharedcfg.LegacyConfig
	TargetConfig          = sharedcfg.TargetConfig
	HealthcheckConfig     = sharedcfg.HealthcheckConfig
	DatabaseConfig        = sharedcfg.DatabaseConfig
	ExtraContainerConfig  = sharedcfg.ExtraContainerConfig
	TerraformConfig       = sharedcfg.TerraformConfig
	DiscoveryConfig       = sharedcfg.DiscoveryConfig
	InfrastructureConfig  = sharedcfg.InfrastructureConfig
	ContainerLimitsConfig = sharedcfg.ContainerLimitsConfig
	LocalStackConfig      = sharedcfg.LocalStackConfig
	ValidationConfig      = sharedcfg.ValidationConfig
	LoadProfileConfig     = sharedcfg.LoadProfileConfig
	NormalizationConfig   = sharedcfg.NormalizationConfig
	RegexScrubber         = sharedcfg.RegexScrubber
	UnorderedArrayRule    = sharedcfg.UnorderedArrayRule
	ParityScoreConfig     = sharedcfg.ParityScoreConfig
	AIConfig              = sharedcfg.AIConfig
	CustomAIConfig        = sharedcfg.CustomAIConfig
	SecurityConfig        = sharedcfg.SecurityConfig
	ServerConfig          = sharedcfg.ServerConfig
	FieldError            = sharedcfg.FieldError
	ValidationErrors      = sharedcfg.ValidationErrors
	ValidateOption        = sharedcfg.ValidateOption
)

// Load reads, parses, applies defaults, and validates a config.yaml file.
func Load(path string, opts ...ValidateOption) (*Config, []byte, string, error) {
	return sharedcfg.Load(path, opts...)
}

// Parse strictly decodes YAML bytes, applies defaults, and validates the configuration.
func Parse(data []byte, opts ...ValidateOption) (*Config, string, error) {
	return sharedcfg.Parse(data, opts...)
}

// WithFilesystemCheck enables verification that legacy.repo_path and target.repo_path exist on disk.
func WithFilesystemCheck(baseDir string) ValidateOption {
	return sharedcfg.WithFilesystemCheck(baseDir)
}
