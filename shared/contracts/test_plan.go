package contracts

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SchemaVersion is the supported contract version across test-plan, parity-report, and diagnostic-payload.
const SchemaVersion = "1.0"

var (
	validHTTPMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	validOrigins     = []string{"openapi", "treesitter", "both"}
)

// TestPlan mirrors docs/03-data-contracts.md Section 2 (output of mc-worker).
type TestPlan struct {
	SchemaVersion   string          `json:"schema_version"`
	RunID           string          `json:"run_id"`
	GeneratedAt     time.Time       `json:"generated_at"`
	SourceContracts SourceContracts `json:"source_contracts"`
	Seed            SeedConfig      `json:"seed"`
	Cases           []TestCase      `json:"cases"`
	LoadScenarios   []LoadScenario  `json:"load_scenarios"`
}

// SourceContracts holds discovered API, DB, AWS, and env contracts across legacy and target.
type SourceContracts struct {
	HTTPRoutes     []HTTPRoute  `json:"http_routes"`
	PostgresTables []string     `json:"postgres_tables"`
	AWSResources   AWSResources `json:"aws_resources"`
	EnvVars        []string     `json:"env_vars"`
}

// HTTPRoute represents a discovered HTTP endpoint contract.
type HTTPRoute struct {
	Method           string         `json:"method"`
	Path             string         `json:"path"`
	SourceOrigin     string         `json:"source_origin"`
	RequestSchema    map[string]any `json:"request_schema,omitempty"`
	ResponseStatuses []int          `json:"response_statuses,omitempty"`
}

// AWSResources lists LocalStack-compatible AWS resources discovered in target/legacy IaC.
type AWSResources struct {
	SQSQueues      []string `json:"sqs_queues"`
	S3Buckets      []string `json:"s3_buckets"`
	DynamoDBTables []string `json:"dynamodb_tables"`
}

// SeedConfig defines SQL fixture seeding and inter-case reset behavior.
type SeedConfig struct {
	SQLFiles          []string `json:"sql_files"`
	ResetBetweenCases bool     `json:"reset_between_cases"`
}

// TestCase describes a single deterministic differential request + side-effect check.
type TestCase struct {
	ID                     string                  `json:"id"`
	Name                   string                  `json:"name"`
	Blocking               bool                    `json:"blocking"`
	Weight                 float64                 `json:"weight"`
	ResetStateBefore       bool                    `json:"reset_state_before"`
	Request                HTTPRequestSpec         `json:"request"`
	SideEffectProbes       SideEffectProbes        `json:"side_effect_probes"`
	NormalizationOverrides *NormalizationOverrides `json:"normalization_overrides,omitempty"`
}

// HTTPRequestSpec holds the exact HTTP request dispatched identically to both twins.
type HTTPRequestSpec struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Query   map[string]string `json:"query"`
	Body    any               `json:"body"`
}

// SideEffectProbes lists storage/cloud targets inspected after executing a TestCase.
type SideEffectProbes struct {
	PostgresTables []string `json:"postgres_tables"`
	SQSQueues      []string `json:"sqs_queues"`
	S3Buckets      []string `json:"s3_buckets"`
	DynamoDBTables []string `json:"dynamodb_tables"`
}

// NormalizationOverrides allows per-case JSONPath masking rules.
type NormalizationOverrides struct {
	IgnoreJSONPaths []string `json:"ignore_json_paths,omitempty"`
}

// LoadScenario defines a concurrent latency comparison workload.
type LoadScenario struct {
	ID              string            `json:"id"`
	Method          string            `json:"method"`
	Path            string            `json:"path"`
	Headers         map[string]string `json:"headers"`
	Body            any               `json:"body"`
	DurationSeconds int               `json:"duration_seconds"`
	Concurrency     int               `json:"concurrency"`
}

// Validate enforces structural and enum invariants on TestPlan.
func (p *TestPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("test plan is nil")
	}
	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("test plan schema_version must be %q, got %q", SchemaVersion, p.SchemaVersion)
	}
	if strings.TrimSpace(p.RunID) == "" {
		return fmt.Errorf("test plan run_id must not be empty")
	}
	if p.GeneratedAt.IsZero() {
		return fmt.Errorf("test plan generated_at must not be zero")
	}
	if p.SourceContracts.HTTPRoutes == nil || p.SourceContracts.PostgresTables == nil || p.SourceContracts.EnvVars == nil {
		return fmt.Errorf("test plan source_contracts slices must be initialized (non-nil)")
	}
	if p.SourceContracts.AWSResources.SQSQueues == nil || p.SourceContracts.AWSResources.S3Buckets == nil || p.SourceContracts.AWSResources.DynamoDBTables == nil {
		return fmt.Errorf("test plan aws_resources slices must be initialized (non-nil)")
	}
	for i, r := range p.SourceContracts.HTTPRoutes {
		if !slices.Contains(validHTTPMethods, r.Method) {
			return fmt.Errorf("http_routes[%d].method invalid: %q", i, r.Method)
		}
		if !strings.HasPrefix(r.Path, "/") {
			return fmt.Errorf("http_routes[%d].path must start with '/': %q", i, r.Path)
		}
		if !slices.Contains(validOrigins, r.SourceOrigin) {
			return fmt.Errorf("http_routes[%d].source_origin invalid: %q", i, r.SourceOrigin)
		}
	}
	if p.Seed.SQLFiles == nil {
		return fmt.Errorf("test plan seed.sql_files must not be nil")
	}
	if len(p.Cases) == 0 {
		return fmt.Errorf("test plan must contain at least 1 test case")
	}
	for i, tc := range p.Cases {
		if strings.TrimSpace(tc.ID) == "" {
			return fmt.Errorf("cases[%d].id must not be empty", i)
		}
		if strings.TrimSpace(tc.Name) == "" {
			return fmt.Errorf("cases[%d].name must not be empty", i)
		}
		if tc.Weight < 0 {
			return fmt.Errorf("cases[%d].weight must be >= 0", i)
		}
		if !slices.Contains(validHTTPMethods, tc.Request.Method) {
			return fmt.Errorf("cases[%d].request.method invalid: %q", i, tc.Request.Method)
		}
		if !strings.HasPrefix(tc.Request.Path, "/") {
			return fmt.Errorf("cases[%d].request.path must start with '/': %q", i, tc.Request.Path)
		}
		if tc.Request.Headers == nil || tc.Request.Query == nil {
			return fmt.Errorf("cases[%d].request headers/query must not be nil", i)
		}
		if tc.SideEffectProbes.PostgresTables == nil || tc.SideEffectProbes.SQSQueues == nil ||
			tc.SideEffectProbes.S3Buckets == nil || tc.SideEffectProbes.DynamoDBTables == nil {
			return fmt.Errorf("cases[%d].side_effect_probes slices must not be nil", i)
		}
	}
	if p.LoadScenarios == nil {
		return fmt.Errorf("test plan load_scenarios must not be nil")
	}
	for i, ls := range p.LoadScenarios {
		if strings.TrimSpace(ls.ID) == "" {
			return fmt.Errorf("load_scenarios[%d].id must not be empty", i)
		}
		if !slices.Contains(validHTTPMethods, ls.Method) {
			return fmt.Errorf("load_scenarios[%d].method invalid: %q", i, ls.Method)
		}
		if ls.DurationSeconds < 1 || ls.Concurrency < 1 {
			return fmt.Errorf("load_scenarios[%d] duration_seconds and concurrency must be >= 1", i)
		}
	}
	return nil
}
