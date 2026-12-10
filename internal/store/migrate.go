package store

// Migration runner (blueprint 3.7): one embedded, forward-only migration set
// applied at boot in lexical order, one transaction per file. schema_migrations
// records what has been applied, so a second boot is a no-op and a crash
// mid-set resumes at the first unapplied file - a file's statements and its
// version row commit together or not at all. There are no down migrations;
// schema changes add NNNN_name.sql and never edit an applied file.

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migration is one embedded file.
type migration struct {
	version int
	name    string
	sql     string
}

// Migrate applies every unapplied embedded migration to db.
func Migrate(ctx context.Context, db *sql.DB) error {
	set, err := embeddedMigrations()
	if err != nil {
		return err
	}
	_, err = applyMigrations(ctx, db, set, time.Now)
	return err
}

// SchemaVersion reports the highest applied migration version (0 on a fresh
// database). It is the operator-visible state used by docs and tests.
func SchemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	if _, err := db.ExecContext(ctx, createSchemaMigrations); err != nil {
		return 0, fmt.Errorf("store: create schema_migrations: %w", err)
	}
	var version int
	err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("store: read schema version: %w", err)
	}
	return version, nil
}

const createSchemaMigrations = `CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at INTEGER NOT NULL
)`

// embeddedMigrations reads and orders the embedded set. Versions must be
// unique; the file name is NNNN_name.sql.
func embeddedMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("store: read migrations: %w", err)
	}

	set := make([]migration, 0, len(entries))
	seen := make(map[int]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, rest, found := strings.Cut(entry.Name(), "_")
		if !found {
			return nil, fmt.Errorf("store: migration %q is not NNNN_name.sql", entry.Name())
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("store: migration %q has an invalid version prefix", entry.Name())
		}
		if other, duplicate := seen[version]; duplicate {
			return nil, fmt.Errorf("store: migrations %q and %q share version %d", other, entry.Name(), version)
		}
		seen[version] = entry.Name()

		body, err := migrationsFS.ReadFile(path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("store: read migration %q: %w", entry.Name(), err)
		}
		set = append(set, migration{
			version: version,
			name:    strings.TrimSuffix(rest, ".sql"),
			sql:     string(body),
		})
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("store: no embedded migrations")
	}
	sort.Slice(set, func(left, right int) bool { return set[left].version < set[right].version })
	return set, nil
}

// applyMigrations runs every migration in set whose version is not yet
// recorded, each in its own transaction together with its version row. It
// returns the versions applied by this call. now stamps applied_at (injected
// for deterministic tests).
func applyMigrations(ctx context.Context, db *sql.DB, set []migration, now func() time.Time) ([]int, error) {
	if _, err := db.ExecContext(ctx, createSchemaMigrations); err != nil {
		return nil, fmt.Errorf("store: create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return nil, err
	}

	var ran []int
	for _, item := range set {
		if applied[item.version] {
			continue
		}
		transaction, err := db.BeginTx(ctx, nil)
		if err != nil {
			return ran, fmt.Errorf("store: begin migration %d: %w", item.version, err)
		}
		if _, err := transaction.ExecContext(ctx, item.sql); err != nil {
			_ = transaction.Rollback()
			return ran, fmt.Errorf("store: apply migration %d_%s: %w", item.version, item.name, err)
		}
		if _, err := transaction.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			item.version, now().UTC().UnixMilli(),
		); err != nil {
			_ = transaction.Rollback()
			return ran, fmt.Errorf("store: record migration %d: %w", item.version, err)
		}
		if err := transaction.Commit(); err != nil {
			return ran, fmt.Errorf("store: commit migration %d: %w", item.version, err)
		}
		ran = append(ran, item.version)
	}
	return ran, nil
}

// appliedVersions loads the recorded version set.
func appliedVersions(ctx context.Context, db *sql.DB) (map[int]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int]bool)
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("store: scan schema_migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate schema_migrations: %w", err)
	}
	return applied, nil
}
