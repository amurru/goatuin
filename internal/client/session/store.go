// Package session persists the agent's conversations in Atuin's
// ai_sessions.db. It ports upstream client/src/store.rs, session.rs and the
// four SQL migrations.
//
// Schema compatibility is a hard requirement: an ai_sessions.db written by
// the Rust client must open, read, resume, and append without loss. The Go
// client therefore never writes upstream's `_sqlx_migrations` bookkeeping
// (a wrong checksum would break the Rust client if it opened the file later);
// it applies idempotent DDL equivalent to the upstream migrations and records
// its own progress separately.
package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	// Register the pure-Go "sqlite" database/sql driver.
	_ "modernc.org/sqlite"
)

// StoredSession is one row of the sessions table.
type StoredSession struct {
	ID              string
	HeadID          *string
	ServerSessionID *string
	Directory       *string
	VCSRoot         *string
	CreatedAt       int64
	UpdatedAt       int64
	ArchivedAt      *int64
}

// StoredEvent is one row of the session event log.
type StoredEvent struct {
	ID           string
	SessionID    string
	ParentID     *string
	InvocationID string
	EventType    string
	EventData    string
	CreatedAt    int64
}

// Store is the SQLite-backed conversation store.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens (creating if needed) the database at path, sets its permissions
// to the user alone, and applies the migrations. busyTimeout bounds lock waits.
func Open(ctx context.Context, path string, busyTimeout time.Duration) (*Store, error) {
	return open(ctx, path, busyTimeout, func() time.Time { return time.Now().UTC() })
}

func open(ctx context.Context, path string, busyTimeout time.Duration, now func() time.Time) (*Store, error) {
	if path == "" {
		return nil, errors.New("session: empty database path")
	}
	if err := mkdirAllParent(path); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dataSourceName(path, busyTimeout))
	if err != nil {
		return nil, fmt.Errorf("session: open %q: %w", path, err)
	}
	// One connection: the persistence actor serializes writes, and a single
	// connection removes self-contention entirely.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	store := &Store{db: db, now: now}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("session: open %q: %w", path, err)
	}
	if err := chmodPrivate(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// OpenMemory opens an in-memory store for tests.
func OpenMemory(ctx context.Context, busyTimeout time.Duration) (*Store, error) {
	return open(ctx, ":memory:", busyTimeout, func() time.Time { return time.Now().UTC() })
}

// Close releases the database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// WithClock pins the time source (tests).
func (s *Store) WithClock(now func() time.Time) *Store {
	s.now = now
	return s
}

// dataSourceName carries the upstream connection settings as a file URI so
// they apply to every pooled connection. busy_timeout goes first, as in the
// server's DSN, so it is in force for the journal-mode switch.
func dataSourceName(path string, busyTimeout time.Duration) string {
	params := url.Values{}
	params.Set("_busy_timeout", strconv.FormatInt(busyTimeout.Milliseconds(), 10))
	params.Set("_journal_mode", "WAL")
	params.Set("_synchronous", "NORMAL")
	// Upstream sets foreign_keys(false); SQLite's default is off and the
	// schema keeps the FK declarations for documentation.
	params.Set("_foreign_keys", "0")
	escaped := (&url.URL{Path: path}).EscapedPath()
	return "file:" + escaped + "?" + params.Encode()
}

// migrate applies the upstream schema idempotently. A database created by the
// Rust client already has every table; a fresh one gets the final shape.
func (s *Store) migrate(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id                  TEXT PRIMARY KEY,
			head_id             TEXT,
			server_session_id   TEXT,
			directory           TEXT,
			vcs_root            TEXT,
			created_at          INTEGER NOT NULL,
			updated_at          INTEGER NOT NULL,
			archived_at         INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS session_events (
			id              TEXT PRIMARY KEY,
			session_id      TEXT NOT NULL,
			parent_id       TEXT,
			invocation_id   TEXT NOT NULL,
			event_type      TEXT NOT NULL,
			event_data      TEXT NOT NULL,
			created_at      INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id)
		)`,
		`CREATE TABLE IF NOT EXISTS session_metadata (
			session_id  TEXT NOT NULL,
			key         TEXT NOT NULL,
			value       TEXT NOT NULL,
			updated_at  INTEGER NOT NULL,
			PRIMARY KEY (session_id, key),
			FOREIGN KEY (session_id) REFERENCES sessions(id)
		)`,
		// Upstream's usage table cached Hub credit snapshots. The standalone
		// client has no Hub, but the table stays so the schema matches.
		`CREATE TABLE IF NOT EXISTS usage (
			user_key    TEXT NOT NULL,
			snapshot    TEXT NOT NULL,
			updated_at  INTEGER NOT NULL,
			PRIMARY KEY (user_key)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_directory  ON sessions(directory)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_updated_at ON sessions(updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_created_at ON sessions(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_session_id    ON session_events(session_id)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_parent_id     ON session_events(parent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_invocation_id ON session_events(invocation_id)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_created_at    ON session_events(created_at)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("session: migrate: %w", err)
		}
	}

	// Upstream renamed git_root to vcs_root in its fourth migration. Detect
	// the old shape instead of assuming the rename already ran.
	columns, err := s.tableColumns(ctx, "sessions")
	if err != nil {
		return err
	}
	if !columns["vcs_root"] && columns["git_root"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE sessions RENAME COLUMN git_root TO vcs_root`); err != nil {
			return fmt.Errorf("session: migrate vcs_root: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_sessions_git_root`); err != nil {
			return fmt.Errorf("session: migrate vcs_root: %w", err)
		}
	}
	// Created after the rename so an old-schema database never hits a
	// missing-column error.
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_sessions_vcs_root ON sessions(vcs_root)`); err != nil {
		return fmt.Errorf("session: migrate: %w", err)
	}
	return nil
}

func (s *Store) tableColumns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT name FROM pragma_table_info('%s')", table))
	if err != nil {
		return nil, fmt.Errorf("session: table info %s: %w", table, err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// CreateSession inserts a session row and returns it.
func (s *Store) CreateSession(ctx context.Context, id string, directory, vcsRoot *string) (StoredSession, error) {
	now := s.now().Unix()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, directory, vcs_root, created_at, updated_at)
		 VALUES (?1, ?2, ?3, ?4, ?4)`,
		id, directory, vcsRoot, now,
	); err != nil {
		return StoredSession{}, fmt.Errorf("session: create: %w", err)
	}
	return StoredSession{ID: id, Directory: directory, VCSRoot: vcsRoot, CreatedAt: now, UpdatedAt: now}, nil
}

// GetSession loads one session by ID.
func (s *Store) GetSession(ctx context.Context, id string) (*StoredSession, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, head_id, server_session_id, directory, vcs_root, created_at, updated_at, archived_at
		 FROM sessions WHERE id = ?1`, id)
	session, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session: get %q: %w", id, err)
	}
	return &session, nil
}

// FindResumableSession returns the most recently updated non-archived session
// matching directory or VCS root within window. A nil window disables
// auto-resume.
func (s *Store) FindResumableSession(ctx context.Context, directory, vcsRoot *string, window *time.Duration) (*StoredSession, error) {
	if window == nil {
		return nil, nil
	}
	cutoff := s.now().Unix() - int64(window.Seconds())

	row := s.db.QueryRowContext(ctx,
		`SELECT id, head_id, server_session_id, directory, vcs_root, created_at, updated_at, archived_at
		 FROM sessions
		 WHERE archived_at IS NULL
		   AND updated_at > ?1
		   AND (directory = ?2 OR (vcs_root IS NOT NULL AND vcs_root = ?3))
		 ORDER BY updated_at DESC
		 LIMIT 1`,
		cutoff, directory, vcsRoot)
	session, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session: find resumable: %w", err)
	}
	return &session, nil
}

// AppendEvent appends one event and advances the session head and update time.
func (s *Store) AppendEvent(ctx context.Context, sessionID, eventID string, parentID *string, invocationID, eventType, eventData string) error {
	now := s.now().Unix()
	transaction, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("session: append event: %w", err)
	}
	defer transaction.Rollback() //nolint:errcheck // no-op after commit

	if _, err := transaction.ExecContext(ctx,
		`INSERT INTO session_events (id, session_id, parent_id, invocation_id, event_type, event_data, created_at)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)`,
		eventID, sessionID, parentID, invocationID, eventType, eventData, now,
	); err != nil {
		return fmt.Errorf("session: append event: %w", err)
	}
	if _, err := transaction.ExecContext(ctx,
		`UPDATE sessions SET head_id = ?1, updated_at = ?2 WHERE id = ?3`,
		eventID, now, sessionID,
	); err != nil {
		return fmt.Errorf("session: append event: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("session: append event: %w", err)
	}
	return nil
}

// LoadEvents returns the session's conversation: the chain of parents back
// from its head, oldest first.
//
// Two terminals that continue one session each append their own branch from
// the event they resumed at, so the events form a tree. The head is the event
// written last, and only its branch is the conversation; a session without a
// head uses its newest event.
func (s *Store) LoadEvents(ctx context.Context, sessionID string) ([]StoredEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`WITH RECURSIVE branch(id, parent_id, depth) AS (
		     SELECT id, parent_id, 0
		         FROM session_events
		         WHERE session_id = ?1
		             AND id = COALESCE(
		                 (SELECT head_id FROM sessions WHERE id = ?1),
		                 (SELECT id FROM session_events WHERE session_id = ?1
		                     ORDER BY created_at DESC, rowid DESC LIMIT 1))
		     UNION ALL
		     SELECT e.id, e.parent_id, branch.depth + 1
		         FROM session_events e
		         JOIN branch ON e.id = branch.parent_id
		         WHERE e.session_id = ?1
		 )
		 SELECT e.id, e.session_id, e.parent_id, e.invocation_id, e.event_type,
		        e.event_data, e.created_at
		     FROM session_events e
		     JOIN branch ON e.id = branch.id
		     ORDER BY branch.depth DESC`,
		sessionID)
	if err != nil {
		return nil, fmt.Errorf("session: load events: %w", err)
	}
	defer rows.Close()

	var events []StoredEvent
	for rows.Next() {
		var event StoredEvent
		if err := rows.Scan(&event.ID, &event.SessionID, &event.ParentID, &event.InvocationID,
			&event.EventType, &event.EventData, &event.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

// UpdateServerSessionID records the server-assigned session ID.
func (s *Store) UpdateServerSessionID(ctx context.Context, sessionID, serverSessionID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET server_session_id = ?1 WHERE id = ?2`,
		serverSessionID, sessionID); err != nil {
		return fmt.Errorf("session: update server id: %w", err)
	}
	return nil
}

// ArchiveSession marks a session archived (excluded from resume).
func (s *Store) ArchiveSession(ctx context.Context, sessionID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET archived_at = ?1 WHERE id = ?2`,
		s.now().Unix(), sessionID); err != nil {
		return fmt.Errorf("session: archive: %w", err)
	}
	return nil
}

// GetMetadata reads a per-session metadata value.
func (s *Store) GetMetadata(ctx context.Context, sessionID, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx,
		`SELECT value FROM session_metadata WHERE session_id = ?1 AND key = ?2`,
		sessionID, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("session: get metadata: %w", err)
	}
	return value, true, nil
}

// SetMetadata upserts a per-session metadata value.
func (s *Store) SetMetadata(ctx context.Context, sessionID, key, value string) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO session_metadata (session_id, key, value, updated_at)
		 VALUES (?1, ?2, ?3, ?4)
		 ON CONFLICT (session_id, key) DO UPDATE SET value = ?3, updated_at = ?4`,
		sessionID, key, value, s.now().Unix()); err != nil {
		return fmt.Errorf("session: set metadata: %w", err)
	}
	return nil
}

func scanSession(row *sql.Row) (StoredSession, error) {
	var session StoredSession
	err := row.Scan(&session.ID, &session.HeadID, &session.ServerSessionID, &session.Directory,
		&session.VCSRoot, &session.CreatedAt, &session.UpdatedAt, &session.ArchivedAt)
	return session, err
}
