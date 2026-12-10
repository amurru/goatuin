package sqlite

// Shared test helpers for the SQLite store tests.

import (
	"context"
	"path/filepath"
	"testing"
)

// openTestStore opens and migrates a fresh file-backed store in a temp dir.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "goatuin.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return st
}

// countRows is a small query helper: it scans one integer column of one row.
func countRows(t *testing.T, st *Store, query string, arguments ...any) int {
	t.Helper()
	var count int
	if err := st.read.QueryRowContext(context.Background(), query, arguments...).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return count
}
