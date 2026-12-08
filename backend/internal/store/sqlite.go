package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store manages the embedded SQLite database in WAL mode with serialized writes
// and concurrent reads, matching docs/01-architecture.md Section 5.
type Store struct {
	writer *sql.DB
	reader *sql.DB
	shared bool
}

// Open initializes SQLite at path (or ":memory:" for in-memory tests), enforces the
// required PRAGMAs, and applies embedded SQL migrations idempotently.
func Open(ctx context.Context, path string) (*Store, error) {
	isMemory := path == ":memory:" || strings.HasPrefix(path, "file::memory:")
	if !isMemory {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create sqlite dir %q: %w", dir, err)
			}
		}
	}

	dsn := buildDSN(path, isMemory)

	writer, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	if err := configureConnection(ctx, writer, isMemory); err != nil {
		_ = writer.Close()
		return nil, err
	}

	reader := writer
	shared := true
	if !isMemory {
		reader, err = sql.Open("sqlite", dsn)
		if err != nil {
			_ = writer.Close()
			return nil, fmt.Errorf("open sqlite reader: %w", err)
		}
		reader.SetMaxOpenConns(4)
		reader.SetMaxIdleConns(4)
		if err := reader.PingContext(ctx); err != nil {
			_ = reader.Close()
			_ = writer.Close()
			return nil, fmt.Errorf("ping sqlite reader: %w", err)
		}
		shared = false
	}

	s := &Store{
		writer: writer,
		reader: reader,
		shared: shared,
	}

	if err := s.applyMigrations(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}

	return s, nil
}

func buildDSN(path string, isMemory bool) string {
	params := url.Values{}
	params.Add("_pragma", "foreign_keys(ON)")
	params.Add("_pragma", "busy_timeout(5000)")
	params.Add("_pragma", "synchronous(NORMAL)")
	params.Add("_pragma", "temp_store(MEMORY)")
	if !isMemory {
		params.Add("_pragma", "journal_mode(WAL)")
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + params.Encode()
}

func configureConnection(ctx context.Context, db *sql.DB, isMemory bool) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping sqlite: %w", err)
	}
	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA temp_store = MEMORY",
	}
	if !isMemory {
		pragmas = append([]string{"PRAGMA journal_mode = WAL"}, pragmas...)
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("exec %q: %w", p, err)
		}
	}
	return nil
}

// Close shuts down reader and writer database pools.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	if !s.shared && s.reader != nil {
		if err := s.reader.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.writer != nil {
		if err := s.writer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Ping verifies the SQLite reader pool is reachable.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.reader == nil {
		return errors.New("sqlite store is closed")
	}
	return s.reader.PingContext(ctx)
}

// QueryPragma returns the current string value of a SQLite PRAGMA (useful in diagnostics/tests).
func (s *Store) QueryPragma(ctx context.Context, name string) (string, error) {
	var val string
	if err := s.reader.QueryRowContext(ctx, "PRAGMA "+name).Scan(&val); err != nil {
		return "", fmt.Errorf("query pragma %s: %w", name, err)
	}
	return val, nil
}

type migrationFile struct {
	version int
	name    string
	sql     string
}

func (s *Store) applyMigrations(ctx context.Context) error {
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version     INTEGER PRIMARY KEY,
			applied_at  TEXT NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	migs := make([]migrationFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix := strings.SplitN(entry.Name(), "_", 2)[0]
		ver, err := strconv.Atoi(prefix)
		if err != nil {
			return fmt.Errorf("parse migration version from %q: %w", entry.Name(), err)
		}
		raw, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migs = append(migs, migrationFile{
			version: ver,
			name:    entry.Name(),
			sql:     string(raw),
		})
	}

	sort.Slice(migs, func(i, j int) bool {
		return migs[i].version < migs[j].version
	})

	for _, mig := range migs {
		var count int
		if err := s.writer.QueryRowContext(ctx, "SELECT COUNT(1) FROM schema_migrations WHERE version = ?", mig.version).Scan(&count); err != nil {
			return fmt.Errorf("check migration %d: %w", mig.version, err)
		}
		if count > 0 {
			continue
		}

		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", mig.name, err)
		}

		if _, err := tx.ExecContext(ctx, mig.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("execute migration %s: %w", mig.name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", mig.version, formatTime(time.Now())); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %s: %w", mig.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", mig.name, err)
		}
	}

	return nil
}
