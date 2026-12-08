package comparator

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

const ignoredMarker = "<IGNORED>"

type compiledScrubber struct {
	re          *regexp.Regexp
	replacement string
}

// Normalizer applies the deterministic 5-step normalization pipeline from
// docs/03-data-contracts.md Section 5.1 before HTTP and side-effect comparison.
type Normalizer struct {
	ignorePaths        []string
	scrubbers          []compiledScrubber
	unorderedArrays    []config.UnorderedArrayRule
	floatEpsilon       float64
	timestampTolerance time.Duration
	headerWhitelist    map[string]string // lower -> canonical header name
}

// NewNormalizer compiles regex scrubbers and normalizes whitelist settings from config.NormalizationConfig.
func NewNormalizer(cfg config.NormalizationConfig) (*Normalizer, error) {
	scrubbers := make([]compiledScrubber, 0, len(cfg.RegexScrubbers))
	for _, rs := range cfg.RegexScrubbers {
		re, err := regexp.Compile(rs.Pattern)
		if err != nil {
			return nil, fmt.Errorf("compile scrubber %q (%s): %w", rs.Name, rs.Pattern, err)
		}
		scrubbers = append(scrubbers, compiledScrubber{
			re:          re,
			replacement: rs.Replacement,
		})
	}

	floatEps := 0.0001
	if cfg.FloatEpsilon != nil {
		floatEps = *cfg.FloatEpsilon
	}
	tsTolMS := 5000
	if cfg.TimestampTolerance != nil {
		tsTolMS = *cfg.TimestampTolerance
	}

	wl := make(map[string]string, len(cfg.HeaderWhitelist))
	for _, h := range cfg.HeaderWhitelist {
		trimmed := strings.TrimSpace(h)
		if trimmed != "" {
			wl[strings.ToLower(trimmed)] = trimmed
		}
	}

	return &Normalizer{
		ignorePaths:        append([]string(nil), cfg.IgnoreJSONPaths...),
		scrubbers:          scrubbers,
		unorderedArrays:    append([]config.UnorderedArrayRule(nil), cfg.UnorderedArrayPaths...),
		floatEpsilon:       floatEps,
		timestampTolerance: time.Duration(tsTolMS) * time.Millisecond,
		headerWhitelist:    wl,
	}, nil
}

// NormalizeHeaders filters headers to the configured case-insensitive whitelist.
func (n *Normalizer) NormalizeHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string)
	if len(n.headerWhitelist) == 0 || len(headers) == 0 {
		return out
	}
	for k, v := range headers {
		if canon, ok := n.headerWhitelist[strings.ToLower(strings.TrimSpace(k))]; ok {
			out[canon] = strings.TrimSpace(v)
		}
	}
	return out
}

// NormalizePayload clones val and applies JSONPath ignoring, regex scrubbing, and unordered array sorting.
// It returns the normalized value alongside sorted deduplicated JSONPaths that were masked.
func (n *Normalizer) NormalizePayload(val any, overrideIgnore []string) (any, []string) {
	cloned := deepCloneJSON(val)
	normalizedSet := make(map[string]struct{})

	// Step 2: JSONPath ignore masking
	allIgnore := make([]string, 0, len(n.ignorePaths)+len(overrideIgnore))
	allIgnore = append(allIgnore, n.ignorePaths...)
	allIgnore = append(allIgnore, overrideIgnore...)
	for _, jp := range allIgnore {
		tokens := parseJSONPath(jp)
		if len(tokens) == 0 {
			continue
		}
		var matched bool
		cloned, matched = applyJSONPathMask(cloned, tokens)
		if matched {
			normalizedSet[jp] = struct{}{}
		}
	}

	// Step 3: Regex scrubbers
	cloned = n.applyScrubbers(cloned)

	// Step 4: Unordered array sorting
	for _, rule := range n.unorderedArrays {
		tokens := parseJSONPath(rule.Path)
		if len(tokens) == 0 {
			continue
		}
		cloned = applyUnorderedArraySort(cloned, tokens, rule.SortBy)
	}

	normalized := make([]string, 0, len(normalizedSet))
	for p := range normalizedSet {
		normalized = append(normalized, p)
	}
	sort.Strings(normalized)
	return cloned, normalized
}

// CompareHTTP executes the full normalized comparison of HTTP status, headers, and JSON/raw payloads.
func (n *Normalizer) CompareHTTP(
	legacyStatus, targetStatus int,
	legacyLatencyMS, targetLatencyMS float64,
	legacyHeaders, targetHeaders map[string]string,
	legacyBody, targetBody any,
	overrideIgnore []string,
) contracts.HTTPDiffResult {
	normLegHdrs := n.NormalizeHeaders(legacyHeaders)
	normTgtHdrs := n.NormalizeHeaders(targetHeaders)
	headerDiffs := compareHeaderMaps(normLegHdrs, normTgtHdrs)

	normLegBody, legFields := n.NormalizePayload(legacyBody, overrideIgnore)
	normTgtBody, tgtFields := n.NormalizePayload(targetBody, overrideIgnore)

	fieldSet := make(map[string]struct{}, len(legFields)+len(tgtFields))
	for _, f := range legFields {
		fieldSet[f] = struct{}{}
	}
	for _, f := range tgtFields {
		fieldSet[f] = struct{}{}
	}
	normalizedFields := make([]string, 0, len(fieldSet))
	for f := range fieldSet {
		normalizedFields = append(normalizedFields, f)
	}
	sort.Strings(normalizedFields)

	jsonDiffs := n.CompareJSON("$", normLegBody, normTgtBody)

	matched := legacyStatus == targetStatus && len(headerDiffs) == 0 && len(jsonDiffs) == 0
	return contracts.HTTPDiffResult{
		Matched:          matched,
		LegacyStatus:     legacyStatus,
		TargetStatus:     targetStatus,
		LegacyLatencyMS:  legacyLatencyMS,
		TargetLatencyMS:  targetLatencyMS,
		LegacyBody:       normLegBody,
		TargetBody:       normTgtBody,
		JSONDiffs:        jsonDiffs,
		HeaderDiffs:      headerDiffs,
		NormalizedFields: normalizedFields,
	}
}

// CompareJSON recursively diffs two already-normalized JSON structures using float_epsilon and timestamp_tolerance_ms.
func (n *Normalizer) CompareJSON(path string, leg, tgt any) []contracts.JSONDiff {
	if leg == nil && tgt == nil {
		return nil
	}
	if leg == nil {
		return []contracts.JSONDiff{{Path: path, Kind: "extra_in_target", LegacyValue: nil, TargetValue: tgt}}
	}
	if tgt == nil {
		return []contracts.JSONDiff{{Path: path, Kind: "missing_in_target", LegacyValue: leg, TargetValue: nil}}
	}

	if lf, okL := toFloat(leg); okL {
		if tf, okT := toFloat(tgt); okT {
			if math.Abs(lf-tf) <= n.floatEpsilon {
				return nil
			}
			return []contracts.JSONDiff{{Path: path, Kind: "value_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		return []contracts.JSONDiff{{Path: path, Kind: "type_mismatch", LegacyValue: leg, TargetValue: tgt}}
	}

	switch lv := leg.(type) {
	case map[string]any:
		tv, ok := tgt.(map[string]any)
		if !ok {
			return []contracts.JSONDiff{{Path: path, Kind: "type_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		keySet := make(map[string]struct{}, len(lv)+len(tv))
		for k := range lv {
			keySet[k] = struct{}{}
		}
		for k := range tv {
			keySet[k] = struct{}{}
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		var diffs []contracts.JSONDiff
		for _, k := range keys {
			childPath := path + "." + k
			lVal, hasL := lv[k]
			tVal, hasT := tv[k]
			if !hasL {
				diffs = append(diffs, contracts.JSONDiff{Path: childPath, Kind: "extra_in_target", LegacyValue: nil, TargetValue: tVal})
				continue
			}
			if !hasT {
				diffs = append(diffs, contracts.JSONDiff{Path: childPath, Kind: "missing_in_target", LegacyValue: lVal, TargetValue: nil})
				continue
			}
			diffs = append(diffs, n.CompareJSON(childPath, lVal, tVal)...)
		}
		return diffs

	case []any:
		tv, ok := tgt.([]any)
		if !ok {
			return []contracts.JSONDiff{{Path: path, Kind: "type_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		var diffs []contracts.JSONDiff
		if len(lv) != len(tv) {
			diffs = append(diffs, contracts.JSONDiff{
				Path:        path,
				Kind:        "length_mismatch",
				LegacyValue: len(lv),
				TargetValue: len(tv),
			})
		}
		minLen := min(len(lv), len(tv))
		for i := 0; i < minLen; i++ {
			diffs = append(diffs, n.CompareJSON(fmt.Sprintf("%s[%d]", path, i), lv[i], tv[i])...)
		}
		return diffs

	case string:
		ts, ok := tgt.(string)
		if !ok {
			return []contracts.JSONDiff{{Path: path, Kind: "type_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		if lv == ts {
			return nil
		}
		if n.timestampsWithinTolerance(lv, ts) {
			return nil
		}
		return []contracts.JSONDiff{{Path: path, Kind: "value_mismatch", LegacyValue: lv, TargetValue: ts}}

	case bool:
		tb, ok := tgt.(bool)
		if !ok {
			return []contracts.JSONDiff{{Path: path, Kind: "type_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		if lv != tb {
			return []contracts.JSONDiff{{Path: path, Kind: "value_mismatch", LegacyValue: lv, TargetValue: tb}}
		}
		return nil

	default:
		if fmt.Sprint(leg) != fmt.Sprint(tgt) {
			return []contracts.JSONDiff{{Path: path, Kind: "value_mismatch", LegacyValue: leg, TargetValue: tgt}}
		}
		return nil
	}
}

func (n *Normalizer) timestampsWithinTolerance(a, b string) bool {
	if n.timestampTolerance <= 0 {
		return false
	}
	ta, errA := parseTimestamp(a)
	if errA != nil {
		return false
	}
	tb, errB := parseTimestamp(b)
	if errB != nil {
		return false
	}
	diff := ta.Sub(tb)
	if diff < 0 {
		diff = -diff
	}
	return diff <= n.timestampTolerance
}

func parseTimestamp(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func compareHeaderMaps(leg, tgt map[string]string) []contracts.HeaderDiff {
	keySet := make(map[string]struct{}, len(leg)+len(tgt))
	for k := range leg {
		keySet[k] = struct{}{}
	}
	for k := range tgt {
		keySet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	diffs := make([]contracts.HeaderDiff, 0)
	for _, k := range keys {
		if leg[k] != tgt[k] {
			diffs = append(diffs, contracts.HeaderDiff{
				Header:      k,
				LegacyValue: leg[k],
				TargetValue: tgt[k],
			})
		}
	}
	return diffs
}

func (n *Normalizer) applyScrubbers(val any) any {
	switch tv := val.(type) {
	case string:
		if tv == ignoredMarker {
			return tv
		}
		out := tv
		for _, sc := range n.scrubbers {
			out = sc.re.ReplaceAllString(out, sc.replacement)
		}
		return out
	case map[string]any:
		for k, v := range tv {
			tv[k] = n.applyScrubbers(v)
		}
		return tv
	case []any:
		for i, v := range tv {
			tv[i] = n.applyScrubbers(v)
		}
		return tv
	default:
		return val
	}
}

type pathToken struct {
	field    string
	wildcard bool
	index    int
	hasIndex bool
}

func parseJSONPath(jp string) []pathToken {
	s := strings.TrimSpace(jp)
	if s == "" || !strings.HasPrefix(s, "$") {
		return nil
	}
	s = strings.TrimPrefix(s, "$")
	s = strings.TrimPrefix(s, ".")
	if s == "" {
		return nil
	}

	var tokens []pathToken
	parts := strings.Split(s, ".")
	for _, part := range parts {
		if part == "" {
			continue
		}
		// Handle field[*], field[0], [*], [0]
		for len(part) > 0 {
			brIdx := strings.IndexByte(part, '[')
			if brIdx < 0 {
				tokens = append(tokens, pathToken{field: part})
				break
			}
			if brIdx > 0 {
				tokens = append(tokens, pathToken{field: part[:brIdx]})
			}
			endIdx := strings.IndexByte(part[brIdx:], ']')
			if endIdx < 0 {
				tokens = append(tokens, pathToken{field: part})
				break
			}
			inside := part[brIdx+1 : brIdx+endIdx]
			if inside == "*" {
				tokens = append(tokens, pathToken{wildcard: true})
			} else if idx, err := strconv.Atoi(inside); err == nil {
				tokens = append(tokens, pathToken{hasIndex: true, index: idx})
			}
			part = part[brIdx+endIdx+1:]
		}
	}
	return tokens
}

func applyJSONPathMask(node any, tokens []pathToken) (any, bool) {
	if len(tokens) == 0 || node == nil {
		return node, false
	}
	tok := tokens[0]
	rest := tokens[1:]

	if tok.wildcard || tok.hasIndex {
		arr, ok := node.([]any)
		if !ok {
			return node, false
		}
		matched := false
		for i := range arr {
			if tok.hasIndex && i != tok.index {
				continue
			}
			if len(rest) == 0 {
				arr[i] = ignoredMarker
				matched = true
			} else {
				var childMatch bool
				arr[i], childMatch = applyJSONPathMask(arr[i], rest)
				if childMatch {
					matched = true
				}
			}
		}
		return arr, matched
	}

	obj, ok := node.(map[string]any)
	if !ok {
		return node, false
	}
	child, exists := obj[tok.field]
	if !exists {
		return obj, false
	}
	if len(rest) == 0 {
		obj[tok.field] = ignoredMarker
		return obj, true
	}
	updated, matched := applyJSONPathMask(child, rest)
	obj[tok.field] = updated
	return obj, matched
}

func applyUnorderedArraySort(node any, tokens []pathToken, sortBy string) any {
	if len(tokens) == 0 || node == nil {
		return node
	}
	tok := tokens[0]
	rest := tokens[1:]

	if tok.wildcard || tok.hasIndex {
		arr, ok := node.([]any)
		if !ok {
			return node
		}
		for i := range arr {
			if tok.hasIndex && i != tok.index {
				continue
			}
			if len(rest) > 0 {
				arr[i] = applyUnorderedArraySort(arr[i], rest, sortBy)
			}
		}
		return arr
	}

	obj, ok := node.(map[string]any)
	if !ok {
		return node
	}
	child, exists := obj[tok.field]
	if !exists {
		return obj
	}
	if len(rest) == 0 {
		if arr, ok := child.([]any); ok {
			sortObjectArray(arr, sortBy)
		}
		return obj
	}
	obj[tok.field] = applyUnorderedArraySort(child, rest, sortBy)
	return obj
}

func sortObjectArray(arr []any, sortBy string) {
	sort.SliceStable(arr, func(i, j int) bool {
		return extractSortKey(arr[i], sortBy) < extractSortKey(arr[j], sortBy)
	})
}

func extractSortKey(elem any, sortBy string) string {
	if m, ok := elem.(map[string]any); ok && sortBy != "" {
		if v, exists := m[sortBy]; exists {
			return fmt.Sprint(v)
		}
	}
	b, _ := json.Marshal(elem)
	return string(b)
}

func deepCloneJSON(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(tv))
		for k, val := range tv {
			cp[k] = deepCloneJSON(val)
		}
		return cp
	case []any:
		cp := make([]any, len(tv))
		for i, val := range tv {
			cp[i] = deepCloneJSON(val)
		}
		return cp
	case json.Number:
		if f, err := tv.Float64(); err == nil {
			return f
		}
		return tv.String()
	default:
		return tv
	}
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
