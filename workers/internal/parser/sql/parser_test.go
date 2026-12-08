package sql

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestParseSQLMigrationsDir(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..", "..", "testdata", "orders-legacy")
	tables, err := ParseDir(repoRoot, "db/migrations")
	if err != nil {
		t.Fatalf("ParseDir failed: %v", err)
	}
	want := []string{"customers", "order_items", "orders"}
	if !slices.Equal(tables, want) {
		t.Errorf("got tables %v; want %v", tables, want)
	}
}
