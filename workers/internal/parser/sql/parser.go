package sql

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/migrationcore/migrationcore/workers/internal/parser"
)

var createTableRe = regexp.MustCompile(`(?is)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:[a-zA-Z_][a-zA-Z0-9_]*\.)?["` + "`" + `]?([a-zA-Z_][a-zA-Z0-9_]*)["` + "`" + `]?\s*\(`)

// ParseDir scans sqlDir inside repoRoot for .sql migration/DDL files and returns
// sorted unique table names extracted from CREATE TABLE statements.
func ParseDir(repoRoot, sqlDir string) ([]string, error) {
	if strings.TrimSpace(sqlDir) == "" {
		return []string{}, nil
	}

	targetDir := sqlDir
	if !filepath.IsAbs(targetDir) {
		targetDir = filepath.Join(repoRoot, sqlDir)
	}
	if _, err := os.Stat(targetDir); os.IsNotExist(err) {
		return []string{}, nil
	}

	files, err := parser.WalkRepoFiles(targetDir, nil, nil, []string{".sql"})
	if err != nil {
		return nil, fmt.Errorf("walk sql dir %q: %w", sqlDir, err)
	}

	seen := make(map[string]struct{})
	for _, f := range files {
		raw, err := parser.SafeReadFile(targetDir, f, 2<<20)
		if err != nil {
			return nil, err
		}
		for _, tbl := range ParseBytes(raw) {
			seen[tbl] = struct{}{}
		}
	}

	tables := make([]string, 0, len(seen))
	for t := range seen {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	return tables, nil
}

// ParseBytes extracts sorted deduplicated table names from SQL DDL statements.
func ParseBytes(raw []byte) []string {
	// Strip single-line SQL comments before regex matching.
	lines := strings.Split(string(raw), "\n")
	var cleaned strings.Builder
	for _, line := range lines {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
	}

	matches := createTableRe.FindAllStringSubmatch(cleaned.String(), -1)
	seen := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		if len(m) > 1 {
			tbl := strings.ToLower(strings.TrimSpace(m[1]))
			if tbl != "" {
				seen[tbl] = struct{}{}
			}
		}
	}

	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
