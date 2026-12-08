package source

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/migrationcore/migrationcore/shared/contracts"
	fsutil "github.com/migrationcore/migrationcore/workers/internal/parser"
)

// DiscoveryResult contains HTTP routes and environment variables extracted from source code.
type DiscoveryResult struct {
	HTTPRoutes []contracts.HTTPRoute
	EnvVars    []string
}

var (
	colonParamRe = regexp.MustCompile(`/:([A-Za-z0-9_]+)`)
	angleParamRe = regexp.MustCompile(`/<([A-Za-z0-9_]+)(?::[^>]+)?>`)
	multiSlashRe = regexp.MustCompile(`/+`)

	// Java Spring Boot patterns
	javaClassMappingRe  = regexp.MustCompile(`@(?:RequestMapping|RestController)\s*\(([^)]*)\)`)
	javaRequestMapValRe = regexp.MustCompile(`(?:value|path)\s*=\s*"([^"]+)"|^\s*"([^"]+)"`)
	javaMethodMapRe     = regexp.MustCompile(`@(Get|Post|Put|Patch|Delete)Mapping(?:\s*\(([^)]*)\))?`)
	javaReqMapMethodRe  = regexp.MustCompile(`@RequestMapping\s*\(([^)]*)\)`)
	javaReqMethodAttrRe = regexp.MustCompile(`RequestMethod\.(GET|POST|PUT|PATCH|DELETE)`)
	javaEnvValueRe      = regexp.MustCompile(`@Value\s*\(\s*"\$\{([A-Za-z0-9_]+)(?::[^}]*)?\}"\s*\)`)
	javaGetenvRe        = regexp.MustCompile(`System\.getenv\s*\(\s*"([A-Za-z0-9_]+)"\s*\)`)
	javaClassDeclRe     = regexp.MustCompile(`(?m)\b(?:public\s+)?class\s+([A-Za-z0-9_]+)\s*\{([\s\S]*?)\n\}`)
	javaFieldRe         = regexp.MustCompile(`(?m)^\s*(?:private|protected|public)\s+(?:final\s+)?([A-Za-z0-9_<>\[\]]+)\s+([A-Za-z0-9_]+)\s*;`)
	javaReqBodyParamRe  = regexp.MustCompile(`@RequestBody\s+(?:@[A-Za-z0-9_]+\s+)*([A-Za-z0-9_]+)\s+[A-Za-z0-9_]+`)

	// TypeScript / JavaScript Express / Fastify / NestJS patterns
	tsExpressRouteRe   = regexp.MustCompile(`(?m)\b(?:app|router|fastify|server)\.(get|post|put|patch|delete)\s*\(\s*['"]([^'"]+)['"]`)
	tsNestControllerRe = regexp.MustCompile(`@Controller\s*\(\s*['"]([^'"]*)['"]\s*\)`)
	tsNestMethodRe     = regexp.MustCompile(`@(Get|Post|Put|Patch|Delete)\s*\(\s*(?:['"]([^'"]*)['"])?\s*\)`)
	tsProcessEnvRe     = regexp.MustCompile(`process\.env\.([A-Z][A-Z0-9_]+)`)

	// PHP Laravel / Symfony patterns
	phpLaravelPrefixRe = regexp.MustCompile(`Route::prefix\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	phpLaravelRouteRe  = regexp.MustCompile(`Route::(get|post|put|patch|delete)\s*\(\s*['"]([^'"]+)['"]`)
	phpSymfonyAttrRe   = regexp.MustCompile(`#\[Route\s*\(\s*['"]([^'"]+)['"][^\]]*methods\s*:\s*\[([^\]]+)\]`)
	phpEnvRe           = regexp.MustCompile(`\b(?:env|getenv)\s*\(\s*['"]([A-Z][A-Z0-9_]+)['"]`)
)

// ParseRepo statically inspects source files in repoRoot according to language.
func ParseRepo(repoRoot, language string, includeGlobs, excludeGlobs []string) (*DiscoveryResult, error) {
	exts := extensionsForLanguage(language)
	files, err := fsutil.WalkRepoFiles(repoRoot, includeGlobs, excludeGlobs, exts)
	if err != nil {
		return nil, fmt.Errorf("walk repo %q for %s: %w", repoRoot, language, err)
	}

	routeMap := make(map[string]contracts.HTTPRoute)
	envSet := make(map[string]struct{})

	// Pre-pass for Go DTO structs across package files.
	goStructs := make(map[string]map[string]any)
	javaClasses := make(map[string]map[string]any)

	fileContents := make(map[string][]byte, len(files))
	for _, f := range files {
		if isTestFile(f) {
			continue
		}
		raw, err := fsutil.SafeReadFile(repoRoot, f, 2<<20)
		if err != nil {
			return nil, err
		}
		fileContents[f] = raw
		if strings.ToLower(language) == "go" && strings.HasSuffix(f, ".go") {
			collectGoStructs(f, raw, goStructs)
		}
		if strings.ToLower(language) == "java" && strings.HasSuffix(f, ".java") {
			collectJavaDTOs(string(raw), javaClasses)
		}
	}

	for _, f := range files {
		raw, ok := fileContents[f]
		if !ok {
			continue
		}
		var routes []contracts.HTTPRoute
		var envs []string

		switch strings.ToLower(language) {
		case "go":
			routes, envs = parseGoFile(f, raw, goStructs)
		case "java":
			routes, envs = parseJavaFile(string(raw), javaClasses)
		case "typescript", "javascript":
			routes, envs = parseTypeScriptFile(string(raw))
		case "php":
			routes, envs = parsePHPFile(string(raw))
		}

		for _, r := range routes {
			key := r.Method + " " + r.Path
			if existing, exists := routeMap[key]; exists {
				if existing.RequestSchema == nil && r.RequestSchema != nil {
					existing.RequestSchema = r.RequestSchema
				}
				existing.ResponseStatuses = mergeInts(existing.ResponseStatuses, r.ResponseStatuses)
				routeMap[key] = existing
			} else {
				routeMap[key] = r
			}
		}
		for _, e := range envs {
			envSet[e] = struct{}{}
		}
	}

	routes := make([]contracts.HTTPRoute, 0, len(routeMap))
	for _, r := range routeMap {
		routes = append(routes, r)
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})

	envs := make([]string, 0, len(envSet))
	for e := range envSet {
		envs = append(envs, e)
	}
	sort.Strings(envs)

	return &DiscoveryResult{
		HTTPRoutes: routes,
		EnvVars:    envs,
	}, nil
}

func extensionsForLanguage(lang string) []string {
	switch strings.ToLower(lang) {
	case "go":
		return []string{".go"}
	case "java":
		return []string{".java"}
	case "typescript", "javascript":
		return []string{".ts", ".tsx", ".js", ".mjs"}
	case "php":
		return []string{".php"}
	default:
		return nil
	}
}

func isTestFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(base, "_test.go") ||
		strings.HasSuffix(base, ".test.ts") ||
		strings.HasSuffix(base, ".spec.ts") ||
		strings.HasSuffix(base, ".test.js") ||
		strings.HasSuffix(base, ".spec.js") ||
		strings.HasSuffix(base, "test.java") ||
		strings.HasSuffix(base, "test.php")
}

// --- Go AST Parser ---

func collectGoStructs(filename string, raw []byte, out map[string]map[string]any) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, raw, 0)
	if err != nil {
		return
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			props := make(map[string]any)
			for _, field := range st.Fields.List {
				if len(field.Names) == 0 {
					continue
				}
				jsonName := jsonFieldName(field)
				if jsonName == "" || jsonName == "-" {
					continue
				}
				props[jsonName] = goExprToJSONSchema(field.Type)
			}
			if len(props) > 0 {
				out[ts.Name.Name] = map[string]any{
					"type":       "object",
					"properties": props,
				}
			}
		}
	}
}

func jsonFieldName(field *ast.Field) string {
	if field.Tag != nil {
		tagVal, err := strconv.Unquote(field.Tag.Value)
		if err == nil {
			if idx := strings.Index(tagVal, `json:"`); idx >= 0 {
				rest := tagVal[idx+6:]
				if end := strings.Index(rest, `"`); end >= 0 {
					parts := strings.Split(rest[:end], ",")
					if parts[0] != "" {
						return parts[0]
					}
				}
			}
		}
	}
	return strings.ToLower(field.Names[0].Name)
}

func goExprToJSONSchema(expr ast.Expr) map[string]any {
	switch t := expr.(type) {
	case *ast.Ident:
		switch t.Name {
		case "string":
			return map[string]any{"type": "string"}
		case "int", "int32", "int64", "uint", "uint64":
			return map[string]any{"type": "integer"}
		case "float32", "float64":
			return map[string]any{"type": "number"}
		case "bool":
			return map[string]any{"type": "boolean"}
		default:
			return map[string]any{"type": "object"}
		}
	case *ast.ArrayType:
		return map[string]any{
			"type":  "array",
			"items": goExprToJSONSchema(t.Elt),
		}
	case *ast.StarExpr:
		return goExprToJSONSchema(t.X)
	default:
		return map[string]any{"type": "object"}
	}
}

func parseGoFile(filename string, raw []byte, structs map[string]map[string]any) ([]contracts.HTTPRoute, []string) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, raw, 0)
	if err != nil {
		return nil, nil
	}

	var routes []contracts.HTTPRoute
	envSet := make(map[string]struct{})

	// Track decoded DTO struct names inside functions to enrich POST/PUT/PATCH schemas.
	var defaultDTO map[string]any
	for _, s := range structs {
		if defaultDTO == nil {
			defaultDTO = s
		}
	}

	var walkStmt func(node ast.Node, prefix string)
	walkStmt = func(node ast.Node, prefix string) {
		if node == nil {
			return
		}
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			// Env vars: os.Getenv("X") / os.LookupEnv("X")
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "os" {
				if (sel.Sel.Name == "Getenv" || sel.Sel.Name == "LookupEnv") && len(call.Args) >= 1 {
					if val, ok := stringLit(call.Args[0]); ok {
						envSet[val] = struct{}{}
					}
				}
			}

			methodName := sel.Sel.Name

			// Chi nested Route("/prefix", func(r chi.Router) { ... }) or Group
			if (methodName == "Route" || methodName == "Group") && len(call.Args) >= 2 {
				if subPrefix, ok := stringLit(call.Args[0]); ok {
					if fnLit, ok := call.Args[1].(*ast.FuncLit); ok {
						walkStmt(fnLit.Body, joinRoutePaths(prefix, subPrefix))
						return false
					}
				}
			}

			// Chi / Gin / Echo: r.Get("/path", ...), r.POST("/path", ...)
			upper := strings.ToUpper(methodName)
			if isHTTPMethod(upper) && len(call.Args) >= 1 {
				if routePath, ok := stringLit(call.Args[0]); ok {
					fullPath := normalizeRoutePath(joinRoutePaths(prefix, routePath))
					var schema map[string]any
					if upper == "POST" || upper == "PUT" || upper == "PATCH" {
						schema = inferGoHandlerDTO(call.Args[1:], structs)
					}
					routes = append(routes, contracts.HTTPRoute{
						Method:        upper,
						Path:          fullPath,
						SourceOrigin:  "treesitter",
						RequestSchema: schema,
					})
				}
			}

			// net/http: HandleFunc("POST /v1/orders", ...) or HandleFunc("/healthz", ...)
			if (methodName == "HandleFunc" || methodName == "Handle") && len(call.Args) >= 1 {
				if spec, ok := stringLit(call.Args[0]); ok {
					m, p := parseNetHTTPPattern(spec)
					fullPath := normalizeRoutePath(joinRoutePaths(prefix, p))
					routes = append(routes, contracts.HTTPRoute{
						Method:       m,
						Path:         fullPath,
						SourceOrigin: "treesitter",
					})
				}
			}

			return true
		})
	}

	walkStmt(file, "")

	envs := make([]string, 0, len(envSet))
	for e := range envSet {
		envs = append(envs, e)
	}
	return routes, envs
}

func inferGoHandlerDTO(args []ast.Expr, structs map[string]map[string]any) map[string]any {
	for _, arg := range args {
		var matched map[string]any
		ast.Inspect(arg, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok {
				if schema, exists := structs[ident.Name]; exists {
					matched = schema
					return false
				}
			}
			return true
		})
		if matched != nil {
			return matched
		}
	}
	return nil
}

func parseNetHTTPPattern(spec string) (string, string) {
	parts := strings.Fields(strings.TrimSpace(spec))
	if len(parts) == 2 && isHTTPMethod(strings.ToUpper(parts[0])) {
		return strings.ToUpper(parts[0]), parts[1]
	}
	return "GET", spec
}

func stringLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return val, true
}

// --- Java Spring Boot Parser ---

func collectJavaDTOs(src string, out map[string]map[string]any) {
	for _, cm := range javaClassDeclRe.FindAllStringSubmatch(src, -1) {
		clsName, body := cm[1], cm[2]
		props := make(map[string]any)
		for _, fm := range javaFieldRe.FindAllStringSubmatch(body, -1) {
			jType, fName := fm[1], fm[2]
			props[toSnakeOrPreserve(fName)] = javaTypeToSchema(jType)
		}
		if len(props) > 0 {
			out[clsName] = map[string]any{
				"type":       "object",
				"properties": props,
			}
		}
	}
}

func javaTypeToSchema(jType string) map[string]any {
	lower := strings.ToLower(jType)
	switch {
	case strings.Contains(lower, "list<") || strings.HasSuffix(lower, "[]"):
		return map[string]any{"type": "array", "items": map[string]any{"type": "object"}}
	case lower == "int" || lower == "integer" || lower == "long":
		return map[string]any{"type": "integer"}
	case lower == "double" || lower == "float" || lower == "bigdecimal":
		return map[string]any{"type": "number"}
	case lower == "boolean":
		return map[string]any{"type": "boolean"}
	default:
		return map[string]any{"type": "string"}
	}
}

func toSnakeOrPreserve(name string) string {
	var sb strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			sb.WriteByte('_')
		}
		sb.WriteRune(r)
	}
	return strings.ToLower(sb.String())
}

func parseJavaFile(src string, classes map[string]map[string]any) ([]contracts.HTTPRoute, []string) {
	var routes []contracts.HTTPRoute
	var envs []string

	classPrefix := ""
	if cm := javaClassMappingRe.FindStringSubmatch(src); len(cm) > 1 {
		if pm := javaRequestMapValRe.FindStringSubmatch(cm[1]); len(pm) > 1 {
			if pm[1] != "" {
				classPrefix = pm[1]
			} else {
				classPrefix = pm[2]
			}
		}
	}

	// Scan line-by-line / annotation context to associate @RequestBody DTOs cleanly.
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		var method, subPath string

		if mm := javaMethodMapRe.FindStringSubmatch(line); len(mm) >= 2 {
			method = strings.ToUpper(mm[1])
			if len(mm) > 2 && mm[2] != "" {
				if pm := javaRequestMapValRe.FindStringSubmatch(mm[2]); len(pm) > 1 {
					subPath = firstNonEmpty(pm[1], pm[2])
				}
			}
		} else if rm := javaReqMapMethodRe.FindStringSubmatch(line); len(rm) > 1 {
			// Skip the class-level annotation if followed closely by class declaration.
			if i+1 < len(lines) && strings.Contains(lines[i+1], " class ") {
				continue
			}
			if mm := javaReqMethodAttrRe.FindStringSubmatch(rm[1]); len(mm) > 1 {
				method = mm[1]
			} else {
				method = "GET"
			}
			if pm := javaRequestMapValRe.FindStringSubmatch(rm[1]); len(pm) > 1 {
				subPath = firstNonEmpty(pm[1], pm[2])
			}
		}

		if method != "" {
			// Look ahead 3 lines for @RequestBody DTO parameter.
			var reqSchema map[string]any
			end := min(i+4, len(lines))
			sig := strings.Join(lines[i:end], " ")
			if rbm := javaReqBodyParamRe.FindStringSubmatch(sig); len(rbm) > 1 {
				reqSchema = classes[rbm[1]]
			}
			routes = append(routes, contracts.HTTPRoute{
				Method:        method,
				Path:          normalizeRoutePath(joinRoutePaths(classPrefix, subPath)),
				SourceOrigin:  "treesitter",
				RequestSchema: reqSchema,
			})
		}
	}

	envSet := make(map[string]struct{})
	for _, m := range javaEnvValueRe.FindAllStringSubmatch(src, -1) {
		envSet[m[1]] = struct{}{}
	}
	for _, m := range javaGetenvRe.FindAllStringSubmatch(src, -1) {
		envSet[m[1]] = struct{}{}
	}
	for e := range envSet {
		envs = append(envs, e)
	}
	return routes, envs
}

// --- TypeScript / JavaScript Parser ---

func parseTypeScriptFile(src string) ([]contracts.HTTPRoute, []string) {
	var routes []contracts.HTTPRoute
	for _, m := range tsExpressRouteRe.FindAllStringSubmatch(src, -1) {
		routes = append(routes, contracts.HTTPRoute{
			Method:       strings.ToUpper(m[1]),
			Path:         normalizeRoutePath(m[2]),
			SourceOrigin: "treesitter",
		})
	}

	ctrlPrefix := ""
	if cm := tsNestControllerRe.FindStringSubmatch(src); len(cm) > 1 {
		ctrlPrefix = cm[1]
	}
	if ctrlPrefix != "" || strings.Contains(src, "@Controller") {
		for _, m := range tsNestMethodRe.FindAllStringSubmatch(src, -1) {
			sub := ""
			if len(m) > 2 {
				sub = m[2]
			}
			routes = append(routes, contracts.HTTPRoute{
				Method:       strings.ToUpper(m[1]),
				Path:         normalizeRoutePath(joinRoutePaths(ctrlPrefix, sub)),
				SourceOrigin: "treesitter",
			})
		}
	}

	envSet := make(map[string]struct{})
	for _, m := range tsProcessEnvRe.FindAllStringSubmatch(src, -1) {
		envSet[m[1]] = struct{}{}
	}
	var envs []string
	for e := range envSet {
		envs = append(envs, e)
	}
	return routes, envs
}

// --- PHP Parser ---

func parsePHPFile(src string) ([]contracts.HTTPRoute, []string) {
	var routes []contracts.HTTPRoute
	prefix := ""
	if pm := phpLaravelPrefixRe.FindStringSubmatch(src); len(pm) > 1 {
		prefix = pm[1]
	}

	for _, m := range phpLaravelRouteRe.FindAllStringSubmatch(src, -1) {
		routes = append(routes, contracts.HTTPRoute{
			Method:       strings.ToUpper(m[1]),
			Path:         normalizeRoutePath(joinRoutePaths(prefix, m[2])),
			SourceOrigin: "treesitter",
		})
	}

	for _, m := range phpSymfonyAttrRe.FindAllStringSubmatch(src, -1) {
		path := normalizeRoutePath(m[1])
		methodsRaw := strings.Split(m[2], ",")
		for _, mr := range methodsRaw {
			method := strings.ToUpper(strings.Trim(mr, " '\""))
			if isHTTPMethod(method) {
				routes = append(routes, contracts.HTTPRoute{
					Method:       method,
					Path:         path,
					SourceOrigin: "treesitter",
				})
			}
		}
	}

	envSet := make(map[string]struct{})
	for _, m := range phpEnvRe.FindAllStringSubmatch(src, -1) {
		envSet[m[1]] = struct{}{}
	}
	var envs []string
	for e := range envSet {
		envs = append(envs, e)
	}
	return routes, envs
}

// --- Shared Helpers ---

func joinRoutePaths(prefix, sub string) string {
	p := strings.TrimSpace(prefix)
	s := strings.TrimSpace(sub)
	if p == "" {
		return s
	}
	if s == "" || s == "/" {
		return p
	}
	return strings.TrimRight(p, "/") + "/" + strings.TrimLeft(s, "/")
}

func normalizeRoutePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = colonParamRe.ReplaceAllString(p, "/{$1}")
	p = angleParamRe.ReplaceAllString(p, "/{$1}")
	p = multiSlashRe.ReplaceAllString(p, "/")
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

func isHTTPMethod(m string) bool {
	switch m {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
		return true
	default:
		return false
	}
}

func mergeInts(a, b []int) []int {
	seen := make(map[int]struct{}, len(a)+len(b))
	var out []int
	for _, v := range append(append([]int{}, a...), b...) {
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	sort.Ints(out)
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
