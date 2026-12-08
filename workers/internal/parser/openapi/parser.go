package openapi

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/migrationcore/migrationcore/shared/contracts"
	"github.com/migrationcore/migrationcore/workers/internal/parser"
)

var (
	supportedMethods = []string{"get", "post", "put", "patch", "delete"}
	colonParamRe     = regexp.MustCompile(`/:([A-Za-z0-9_]+)`)
)

// ParseFile parses an OpenAPI 3.x or Swagger 2.0 specification (YAML or JSON)
// located inside repoRoot and returns normalized HTTP route contracts.
func ParseFile(repoRoot, specPath string) ([]contracts.HTTPRoute, error) {
	raw, err := parser.SafeReadFile(repoRoot, specPath, 4<<20)
	if err != nil {
		return nil, fmt.Errorf("read openapi spec: %w", err)
	}
	return ParseBytes(raw)
}

// ParseBytes parses raw OpenAPI YAML/JSON bytes into contracts.HTTPRoute entries.
func ParseBytes(raw []byte) ([]contracts.HTTPRoute, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode openapi spec: %w", err)
	}
	if len(doc) == 0 {
		return nil, fmt.Errorf("openapi spec is empty")
	}

	pathsRaw, ok := asStringMap(doc["paths"])
	if !ok || len(pathsRaw) == 0 {
		return nil, fmt.Errorf("openapi spec contains no paths")
	}

	pathKeys := make([]string, 0, len(pathsRaw))
	for p := range pathsRaw {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)

	var routes []contracts.HTTPRoute
	for _, rawPath := range pathKeys {
		pathItem, ok := asStringMap(pathsRaw[rawPath])
		if !ok {
			continue
		}
		normPath := normalizePathParams(rawPath)

		for _, method := range supportedMethods {
			opRaw, exists := pathItem[method]
			if !exists {
				continue
			}
			op, ok := asStringMap(opRaw)
			if !ok {
				continue
			}

			reqSchema := extractRequestSchema(doc, op)
			statuses := extractResponseStatuses(op)

			routes = append(routes, contracts.HTTPRoute{
				Method:           strings.ToUpper(method),
				Path:             normPath,
				SourceOrigin:     "openapi",
				RequestSchema:    reqSchema,
				ResponseStatuses: statuses,
			})
		}
	}

	return routes, nil
}

func normalizePathParams(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return colonParamRe.ReplaceAllString(p, "/{$1}")
}

func extractRequestSchema(doc, op map[string]any) map[string]any {
	// OpenAPI 3.x: requestBody.content["application/json"].schema
	if rb, ok := asStringMap(op["requestBody"]); ok {
		rb = resolveIfRef(doc, rb, map[string]bool{})
		if content, ok := asStringMap(rb["content"]); ok {
			for _, mediaType := range []string{"application/json", "*/*"} {
				if mt, ok := asStringMap(content[mediaType]); ok {
					if schema, ok := asStringMap(mt["schema"]); ok {
						return resolveSchema(doc, schema, map[string]bool{})
					}
				}
			}
			// Fallback to any JSON-like media type.
			for k, v := range content {
				if strings.Contains(k, "json") {
					if mt, ok := asStringMap(v); ok {
						if schema, ok := asStringMap(mt["schema"]); ok {
							return resolveSchema(doc, schema, map[string]bool{})
						}
					}
				}
			}
		}
	}

	// Swagger 2.0: parameters with in: body
	if params, ok := op["parameters"].([]any); ok {
		for _, pRaw := range params {
			pMap, ok := asStringMap(pRaw)
			if !ok {
				continue
			}
			if pMap["in"] == "body" {
				if schema, ok := asStringMap(pMap["schema"]); ok {
					return resolveSchema(doc, schema, map[string]bool{})
				}
			}
		}
	}
	return nil
}

func extractResponseStatuses(op map[string]any) []int {
	respMap, ok := asStringMap(op["responses"])
	if !ok {
		return nil
	}
	seen := make(map[int]struct{})
	var codes []int
	for codeStr := range respMap {
		code, err := strconv.Atoi(strings.TrimSpace(codeStr))
		if err != nil || code < 100 || code > 599 {
			continue
		}
		if _, dup := seen[code]; !dup {
			seen[code] = struct{}{}
			codes = append(codes, code)
		}
	}
	sort.Ints(codes)
	return codes
}

func resolveIfRef(doc, m map[string]any, visited map[string]bool) map[string]any {
	ref, ok := m["$ref"].(string)
	if !ok || ref == "" || visited[ref] {
		return m
	}
	visited[ref] = true
	if target := lookupJSONPointer(doc, ref); target != nil {
		return target
	}
	return m
}

func resolveSchema(doc, schema map[string]any, visited map[string]bool) map[string]any {
	if schema == nil {
		return nil
	}
	if ref, ok := schema["$ref"].(string); ok && ref != "" {
		if visited[ref] {
			return map[string]any{"type": "object"}
		}
		nextVisited := cloneVisited(visited)
		nextVisited[ref] = true
		if target := lookupJSONPointer(doc, ref); target != nil {
			return resolveSchema(doc, target, nextVisited)
		}
	}

	out := make(map[string]any, len(schema))
	for k, v := range schema {
		switch k {
		case "properties":
			if props, ok := asStringMap(v); ok {
				resolvedProps := make(map[string]any, len(props))
				for propName, propVal := range props {
					if propMap, ok := asStringMap(propVal); ok {
						resolvedProps[propName] = resolveSchema(doc, propMap, visited)
					} else {
						resolvedProps[propName] = propVal
					}
				}
				out[k] = resolvedProps
			}
		case "items":
			if itemMap, ok := asStringMap(v); ok {
				out[k] = resolveSchema(doc, itemMap, visited)
			} else {
				out[k] = v
			}
		default:
			out[k] = normalizeYAMLValue(v)
		}
	}
	return out
}

func lookupJSONPointer(doc map[string]any, ref string) map[string]any {
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
	var cur any = doc
	for _, part := range parts {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := asStringMap(cur)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	m, _ := asStringMap(cur)
	return m
}

func cloneVisited(v map[string]bool) map[string]bool {
	cp := make(map[string]bool, len(v))
	for k, val := range v {
		cp[k] = val
	}
	return cp
}

func asStringMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return out, true
	default:
		return nil, false
	}
}

func normalizeYAMLValue(v any) any {
	switch tv := v.(type) {
	case map[any]any:
		m, _ := asStringMap(tv)
		return m
	case []any:
		cp := make([]any, len(tv))
		for i, item := range tv {
			cp[i] = normalizeYAMLValue(item)
		}
		return cp
	default:
		return v
	}
}
