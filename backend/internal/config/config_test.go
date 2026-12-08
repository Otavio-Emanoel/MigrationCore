package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const minimalValidYAML = `
schema_version: "1.0"
project:
  name: "orders-service"
legacy:
  repo_path: "./legacy"
  language: "java"
target:
  repo_path: "./target"
  language: "go"
ai:
  provider: "claude-code"
`

func TestLoadRootConfigYAML(t *testing.T) {
	t.Parallel()

	cfg, raw, hash, err := Load(filepath.Join("..", "..", "..", "config.yaml"))
	if err != nil {
		t.Fatalf("Load root config.yaml failed: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("expected non-empty raw config bytes")
	}
	if !strings.HasPrefix(hash, "sha256:") || len(hash) != 71 {
		t.Fatalf("unexpected config hash format: %q", hash)
	}
	if cfg.Project.Name != "orders-service-migration" {
		t.Errorf("got project.name %q; want %q", cfg.Project.Name, "orders-service-migration")
	}
	if cfg.EffectiveMaxHealingAttempts() != 3 {
		t.Errorf("got max_healing_attempts %d; want 3", cfg.EffectiveMaxHealingAttempts())
	}
	if cfg.EffectiveMinParityScore() != 98.0 {
		t.Errorf("got min_score %v; want 98.0", cfg.EffectiveMinParityScore())
	}
}

func TestParseDefaultsAndZeroOverrides(t *testing.T) {
	t.Parallel()

	cfg, _, err := Parse([]byte(minimalValidYAML))
	if err != nil {
		t.Fatalf("Parse minimalValidYAML failed: %v", err)
	}

	if cfg.Discovery.Strategy != "hybrid" {
		t.Errorf("default discovery.strategy = %q; want hybrid", cfg.Discovery.Strategy)
	}
	if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 8080 {
		t.Errorf("unexpected server defaults: %s:%d", cfg.Server.Host, cfg.Server.Port)
	}
	if cfg.EffectiveMaxHealingAttempts() != 3 {
		t.Errorf("default max_healing_attempts = %d; want 3", cfg.EffectiveMaxHealingAttempts())
	}
	if !cfg.ShouldRedactSecrets() {
		t.Error("expected redact_secrets default true")
	}

	// Explicit zero/false overrides must be preserved instead of overwritten by defaults.
	overrideYAML := `
schema_version: "1.0"
project:
  name: "orders-service"
legacy:
  repo_path: "./legacy"
  language: "java"
target:
  repo_path: "./target"
  language: "go"
validation:
  side_effect_settle_ms: 0
parity_score:
  min_score: 0
  fail_on_blocking_mismatch: false
ai:
  provider: "claude-code"
  max_healing_attempts: 0
  heal_infra_errors: false
security:
  redact_secrets: false
`
	cfgOverride, _, err := Parse([]byte(overrideYAML))
	if err != nil {
		t.Fatalf("Parse overrideYAML failed: %v", err)
	}
	if *cfgOverride.Validation.SideEffectSettleMS != 0 {
		t.Errorf("side_effect_settle_ms = %d; want 0", *cfgOverride.Validation.SideEffectSettleMS)
	}
	if cfgOverride.EffectiveMinParityScore() != 0 {
		t.Errorf("min_score = %v; want 0", cfgOverride.EffectiveMinParityScore())
	}
	if cfgOverride.ShouldFailOnBlockingMismatch() {
		t.Error("expected fail_on_blocking_mismatch=false")
	}
	if cfgOverride.EffectiveMaxHealingAttempts() != 0 {
		t.Errorf("max_healing_attempts = %d; want 0", cfgOverride.EffectiveMaxHealingAttempts())
	}
	if cfgOverride.ShouldHealInfraErrors() {
		t.Error("expected heal_infra_errors=false")
	}
	if cfgOverride.ShouldRedactSecrets() {
		t.Error("expected redact_secrets=false")
	}
}

func TestParseValidationErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		yamlInput string
		wantField string
	}{
		{
			name:      "empty yaml",
			yamlInput: "   \n",
			wantField: "config",
		},
		{
			name:      "wrong schema version",
			yamlInput: strings.Replace(minimalValidYAML, `"1.0"`, `"2.0"`, 1),
			wantField: "schema_version",
		},
		{
			name:      "invalid project name uppercase",
			yamlInput: strings.Replace(minimalValidYAML, `"orders-service"`, `"OrdersService"`, 1),
			wantField: "project.name",
		},
		{
			name:      "unsupported language",
			yamlInput: strings.Replace(minimalValidYAML, `"java"`, `"ruby"`, 1),
			wantField: "legacy.language",
		},
		{
			name: "shell metacharacter in compile_gate_command",
			yamlInput: strings.Replace(minimalValidYAML, `  language: "go"`, `  language: "go"
  compile_gate_command: "go test ./... && rm -rf /"`, 1),
			wantField: "target.compile_gate_command",
		},
		{
			name: "weights do not sum to 1.0",
			yamlInput: minimalValidYAML + `
parity_score:
  weights:
    http: 0.50
    postgres: 0.10
`,
			wantField: "parity_score.weights",
		},
		{
			name:      "custom provider missing command",
			yamlInput: strings.Replace(minimalValidYAML, `"claude-code"`, `"custom"`, 1),
			wantField: "ai.custom.command",
		},
		{
			name: "unsupported localstack service",
			yamlInput: minimalValidYAML + `
infrastructure:
  localstack:
    enabled: true
    services: ["sqs", "eks"]
`,
			wantField: "infrastructure.localstack.services[1]",
		},
		{
			name: "protected path inside security.allowed_paths",
			yamlInput: minimalValidYAML + `
security:
  allowed_paths: ["internal/**", "config.yaml"]
`,
			wantField: "security.allowed_paths[1]",
		},
		{
			name: "path traversal in security.allowed_paths",
			yamlInput: minimalValidYAML + `
security:
  allowed_paths: ["../secrets/**"]
`,
			wantField: "security.allowed_paths[0]",
		},
		{
			name: "invalid regex in normalization",
			yamlInput: minimalValidYAML + `
normalization:
  regex_scrubbers:
    - name: "bad"
      pattern: "[unclosed"
      replacement: "x"
`,
			wantField: "normalization.regex_scrubbers[0].pattern",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := Parse([]byte(tt.yamlInput))
			if err == nil {
				t.Fatalf("expected validation error for %s, got nil", tt.name)
			}
			var valErrs *ValidationErrors
			if !errors.As(err, &valErrs) {
				t.Fatalf("expected *ValidationErrors, got %T: %v", err, err)
			}
			found := false
			for _, fe := range valErrs.Errors {
				if fe.Field == tt.wantField {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected error on field %q, got errors: %v", tt.wantField, valErrs.Errors)
			}
		})
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	t.Parallel()

	badYAML := minimalValidYAML + "\nunknown_top_key: true\n"
	_, _, err := Parse([]byte(badYAML))
	if err == nil {
		t.Fatal("expected error for unknown YAML field, got nil")
	}
}

func TestWithFilesystemCheck(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	legacyDir := filepath.Join(dir, "legacy")
	targetDir := filepath.Join(dir, "target")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Missing .git inside target must fail.
	if _, _, err := Parse([]byte(minimalValidYAML), WithFilesystemCheck(dir)); err == nil {
		t.Fatal("expected filesystem check to fail when target/.git is missing")
	}

	if err := os.MkdirAll(filepath.Join(targetDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Parse([]byte(minimalValidYAML), WithFilesystemCheck(dir)); err != nil {
		t.Fatalf("expected filesystem check to pass, got: %v", err)
	}
}
