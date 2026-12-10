package store

// Migration runner tests (P3-01 acceptance): fresh apply, second-boot no-op,
// and forward-only resume after a partial set.

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// openRawDB opens a bare SQLite file for the runner tests (the sqlite package
// would import this one, so the tests speak to the driver directly).
func openRawDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "migrations.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping raw db: %v", err)
	}
	return db
}

func TestMigrateFreshAndSecondBootNoop(t *testing.T) {
	ctx := context.Background()
	db := openRawDB(t)

	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	version, err := SchemaVersion(ctx, db)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != 3 {
		t.Fatalf("schema version after first boot = %d, want 3", version)
	}

	// Second boot: the embedded set is fully applied, so nothing runs.
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("embeddedMigrations: %v", err)
	}
	ran, err := applyMigrations(ctx, db, set, time.Now)
	if err != nil {
		t.Fatalf("second applyMigrations: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("second boot applied %v, want nothing", ran)
	}

	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if count != len(set) {
		t.Fatalf("schema_migrations rows = %d, want %d", count, len(set))
	}
}

func TestMigrateResumesForwardAfterPartialSet(t *testing.T) {
	ctx := context.Background()
	db := openRawDB(t)
	fixedNow := func() time.Time { return time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC) }

	good := []migration{
		{version: 1, name: "0001_a", sql: `CREATE TABLE a (id INTEGER);`},
		{version: 2, name: "0002_b", sql: `CREATE TABLE b (id INTEGER);`},
	}
	broken := []migration{
		{version: 1, name: "0001_a", sql: `CREATE TABLE a (id INTEGER);`},
		{version: 2, name: "0002_b", sql: `CREATE TABLE b (`}, // syntax error
	}

	// The broken set applies 0001, then 0002 fails and rolls back.
	ran, err := applyMigrations(ctx, db, broken, fixedNow)
	if err == nil {
		t.Fatal("applyMigrations with a broken file succeeded")
	}
	if len(ran) != 1 || ran[0] != 1 {
		t.Fatalf("applied before failure = %v, want [1]", ran)
	}
	version, err := SchemaVersion(ctx, db)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != 1 {
		t.Fatalf("version after failed set = %d, want 1", version)
	}
	var table string
	err = db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='b'`).Scan(&table)
	if err != sql.ErrNoRows {
		t.Fatalf("table b exists after rollback (err=%v)", err)
	}

	// The fixed set resumes at 0002 only.
	ran, err = applyMigrations(ctx, db, good, fixedNow)
	if err != nil {
		t.Fatalf("resume applyMigrations: %v", err)
	}
	if len(ran) != 1 || ran[0] != 2 {
		t.Fatalf("resumed migrations = %v, want [2]", ran)
	}
	version, err = SchemaVersion(ctx, db)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != 2 {
		t.Fatalf("version after resume = %d, want 2", version)
	}
}

func TestEmbeddedMigrationsAreOrderedAndUnique(t *testing.T) {
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("embeddedMigrations: %v", err)
	}
	if len(set) == 0 {
		t.Fatal("no embedded migrations")
	}
	for index := 1; index < len(set); index++ {
		if set[index-1].version >= set[index].version {
			t.Fatalf("migrations out of order: %d then %d", set[index-1].version, set[index].version)
		}
	}
	for _, item := range set {
		if item.sql == "" {
			t.Fatalf("migration %d_%s is empty", item.version, item.name)
		}
	}
}
