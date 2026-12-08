package provisioner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

var safeSQLTableRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// ApplySQLDir executes all .sql files in dir (sorted lexically) against the PostgreSQL DSN.
func ApplySQLDir(ctx context.Context, dsn, baseDir, dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	resolved := dir
	if !filepath.IsAbs(resolved) && baseDir != "" {
		resolved = filepath.Join(baseDir, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat sql dir %q: %w", resolved, err)
	}
	if !info.IsDir() {
		return nil
	}

	entries, err := os.ReadDir(resolved)
	if err != nil {
		return fmt.Errorf("read sql dir %q: %w", resolved, err)
	}
	var sqlFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".sql") {
			sqlFiles = append(sqlFiles, filepath.Join(resolved, e.Name()))
		}
	}
	sort.Strings(sqlFiles)
	return ApplySQLFiles(ctx, dsn, "", sqlFiles)
}

// ApplySQLFiles executes each SQL file in order against the PostgreSQL DSN.
func ApplySQLFiles(ctx context.Context, dsn, baseDir string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect postgres for sql seed: %w", err)
	}
	defer conn.Close(ctx)

	for _, f := range files {
		if strings.TrimSpace(f) == "" {
			continue
		}
		resolved := f
		if !filepath.IsAbs(resolved) && baseDir != "" {
			resolved = filepath.Join(baseDir, resolved)
		}
		raw, err := os.ReadFile(resolved)
		if err != nil {
			return fmt.Errorf("read sql file %q: %w", resolved, err)
		}
		stmt := strings.TrimSpace(string(raw))
		if stmt == "" {
			continue
		}
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("exec sql file %q: %w", resolved, err)
		}
	}
	return nil
}

// ResetPostgresTables truncates monitored tables deterministically and reapplies seed SQL files.
func ResetPostgresTables(ctx context.Context, dsn string, tables []string, baseDir string, seedFiles []string) error {
	if len(tables) > 0 {
		valid := make([]string, 0, len(tables))
		for _, tbl := range tables {
			if !safeSQLTableRe.MatchString(tbl) {
				return fmt.Errorf("unsafe table name %q", tbl)
			}
			valid = append(valid, tbl)
		}

		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return fmt.Errorf("connect postgres for reset: %w", err)
		}
		_, execErr := conn.Exec(ctx, "TRUNCATE TABLE "+strings.Join(valid, ", ")+" RESTART IDENTITY CASCADE")
		_ = conn.Close(ctx)
		if execErr != nil {
			return fmt.Errorf("truncate tables: %w", execErr)
		}
	}

	return ApplySQLFiles(ctx, dsn, baseDir, seedFiles)
}
