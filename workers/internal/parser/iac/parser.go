package iac

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/workers/internal/parser"
)

var (
	tfResourceHdrRe = regexp.MustCompile(`resource\s+"(aws_sqs_queue|aws_s3_bucket|aws_dynamodb_table)"\s+"([A-Za-z0-9_-]+)"\s*\{`)
	tfAttrNameRe    = regexp.MustCompile(`(?m)^\s*(?:name|bucket)\s*=\s*"([^"]+)"`)
	tfAttrVarRe     = regexp.MustCompile(`(?m)^\s*(?:name|bucket)\s*=\s*var\.([A-Za-z0-9_-]+)`)
	tfVarDefault    = regexp.MustCompile(`(?ms)variable\s+"([A-Za-z0-9_-]+)"\s*\{[^}]*?default\s*=\s*"([^"]+)"`)
	tfRedriveRe     = regexp.MustCompile(`redrive_policy\s*=`)
	tfVarInterp     = regexp.MustCompile(`\$\{var\.([A-Za-z0-9_-]+)\}`)
	tfvarsLineRe    = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9_-]+)\s*=\s*"([^"]+)"`)
)

// Result holds cloud resources and environment variable names extracted from Terraform and Compose files.
type Result struct {
	AWSResources contracts.AWSResources
	EnvVars      []string
}

// ParseRepo inspects terraformDir and docker-compose*.yml inside repoRoot.
func ParseRepo(repoRoot, terraformDir string, varFiles []string) (*Result, error) {
	res := &Result{
		AWSResources: contracts.AWSResources{
			SQSQueues:      []string{},
			S3Buckets:      []string{},
			DynamoDBTables: []string{},
		},
		EnvVars: []string{},
	}

	vars := make(map[string]string)

	if strings.TrimSpace(terraformDir) != "" {
		absTF := terraformDir
		if !filepath.IsAbs(absTF) {
			absTF = filepath.Join(repoRoot, terraformDir)
		}
		if resolvedAbsTF, err := filepath.Abs(absTF); err == nil {
			absTF = resolvedAbsTF
		}
		if _, err := os.Stat(absTF); err == nil {
			for _, vf := range varFiles {
				if raw, err := parser.SafeReadFile(absTF, vf, 1<<20); err == nil {
					for _, m := range tfvarsLineRe.FindAllStringSubmatch(string(raw), -1) {
						vars[m[1]] = m[2]
					}
				}
			}

			tfFiles, err := parser.WalkRepoFiles(absTF, nil, nil, []string{".tf"})
			if err != nil {
				return nil, fmt.Errorf("walk terraform dir %q: %w", terraformDir, err)
			}

			var combined strings.Builder
			for _, f := range tfFiles {
				raw, err := parser.SafeReadFile(absTF, f, 2<<20)
				if err != nil {
					return nil, err
				}
				combined.Write(raw)
				combined.WriteByte('\n')
			}

			awsRes := ParseTerraformText(combined.String(), vars)
			res.AWSResources = awsRes
		}
	}

	composeVars, err := parseComposeEnvVars(repoRoot)
	if err != nil {
		return nil, err
	}
	res.EnvVars = composeVars

	return res, nil
}

// ParseTerraformText extracts SQS queues, S3 buckets, and DynamoDB tables from Terraform HCL.
func ParseTerraformText(hcl string, overrides map[string]string) contracts.AWSResources {
	vars := make(map[string]string)
	for _, m := range tfVarDefault.FindAllStringSubmatch(hcl, -1) {
		vars[m[1]] = m[2]
	}
	for k, v := range overrides {
		vars[k] = v
	}

	sqsSet := make(map[string]struct{})
	s3Set := make(map[string]struct{})
	ddbSet := make(map[string]struct{})

	for _, block := range extractTFResources(hcl) {
		resType, resLabel, body := block.resType, block.resLabel, block.body
		name := resLabel
		if resolvedAttr := extractTopLevelAttr(body, vars); resolvedAttr != "" {
			name = resolvedAttr
		}
		if name == "" {
			continue
		}

		switch resType {
		case "aws_sqs_queue":
			sqsSet[name] = struct{}{}
			if tfRedriveRe.MatchString(body) && !strings.HasSuffix(name, "-dlq") {
				// Ensure the associated DLQ is discovered if named conventionally alongside the main queue.
				if _, exists := sqsSet[name+"-dlq"]; !exists && strings.Contains(hcl, name+"-dlq") {
					sqsSet[name+"-dlq"] = struct{}{}
				}
			}
		case "aws_s3_bucket":
			s3Set[name] = struct{}{}
		case "aws_dynamodb_table":
			ddbSet[name] = struct{}{}
		}
	}

	return contracts.AWSResources{
		SQSQueues:      sortedKeys(sqsSet),
		S3Buckets:      sortedKeys(s3Set),
		DynamoDBTables: sortedKeys(ddbSet),
	}
}

func extractTopLevelAttr(body string, vars map[string]string) string {
	depth := 0
	inQuote := false
	escaped := false
	var line strings.Builder

	evalLine := func(rawLine string) string {
		if nm := tfAttrNameRe.FindStringSubmatch(rawLine); len(nm) > 1 {
			return resolveTFVars(nm[1], vars)
		}
		if vm := tfAttrVarRe.FindStringSubmatch(rawLine); len(vm) > 1 {
			if val, ok := vars[vm[1]]; ok && strings.TrimSpace(val) != "" {
				return val
			}
		}
		return ""
	}

	for i := 0; i < len(body); i++ {
		ch := body[i]
		if ch == '\n' {
			if depth == 0 && !inQuote {
				if val := evalLine(line.String()); val != "" {
					return val
				}
			}
			line.Reset()
			continue
		}
		line.WriteByte(ch)

		if escaped {
			escaped = false
			continue
		}
		if inQuote {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inQuote = false
			}
			continue
		}
		switch ch {
		case '"':
			inQuote = true
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		}
	}
	if depth == 0 && !inQuote && line.Len() > 0 {
		return evalLine(line.String())
	}
	return ""
}

func resolveTFVars(s string, vars map[string]string) string {
	return tfVarInterp.ReplaceAllStringFunc(s, func(match string) string {
		sub := tfVarInterp.FindStringSubmatch(match)
		if len(sub) > 1 {
			if val, ok := vars[sub[1]]; ok {
				return val
			}
		}
		return match
	})
}

func parseComposeEnvVars(repoRoot string) ([]string, error) {
	files, err := parser.WalkRepoFiles(repoRoot, nil, nil, []string{".yml", ".yaml"})
	if err != nil {
		return nil, fmt.Errorf("walk compose files: %w", err)
	}

	envSet := make(map[string]struct{})
	for _, f := range files {
		base := strings.ToLower(filepath.Base(f))
		if !strings.HasPrefix(base, "docker-compose") && base != "compose.yaml" && base != "compose.yml" {
			continue
		}
		raw, err := parser.SafeReadFile(repoRoot, f, 1<<20)
		if err != nil {
			return nil, err
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			continue
		}
		services, ok := doc["services"].(map[string]any)
		if !ok {
			continue
		}
		for _, svcRaw := range services {
			svc, ok := svcRaw.(map[string]any)
			if !ok {
				continue
			}
			switch env := svc["environment"].(type) {
			case map[string]any:
				for k := range env {
					if strings.TrimSpace(k) != "" {
						envSet[k] = struct{}{}
					}
				}
			case []any:
				for _, item := range env {
					str, ok := item.(string)
					if !ok {
						continue
					}
					key := strings.SplitN(str, "=", 2)[0]
					if strings.TrimSpace(key) != "" {
						envSet[strings.TrimSpace(key)] = struct{}{}
					}
				}
			}
		}
	}
	return sortedKeys(envSet), nil
}

type tfResourceBlock struct {
	resType  string
	resLabel string
	body     string
}

func extractTFResources(hcl string) []tfResourceBlock {
	var blocks []tfResourceBlock
	matches := tfResourceHdrRe.FindAllStringSubmatchIndex(hcl, -1)
	for _, idx := range matches {
		resType := hcl[idx[2]:idx[3]]
		resLabel := hcl[idx[4]:idx[5]]
		start := idx[1] // character immediately after opening '{'
		depth := 1
		inQuote := false
		escaped := false
		end := -1

		for i := start; i < len(hcl); i++ {
			ch := hcl[i]
			if escaped {
				escaped = false
				continue
			}
			if inQuote {
				if ch == '\\' {
					escaped = true
				} else if ch == '"' {
					inQuote = false
				}
				continue
			}
			switch ch {
			case '"':
				inQuote = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i
				}
			}
			if end >= 0 {
				break
			}
		}

		if end >= start {
			blocks = append(blocks, tfResourceBlock{
				resType:  resType,
				resLabel: resLabel,
				body:     hcl[start:end],
			})
		}
	}
	return blocks
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
