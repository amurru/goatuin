package sqlite

// SQLite implementation of the store seam (blueprint 3.7). This package is
// the only place in goatuin that speaks SQL; callers see internal/store's
// interfaces.
//
// modernc.org/sqlite is a pure-Go (CGo-free) single-writer engine, so the
// pool is split the low-drama way: one serialized write pool
// (SetMaxOpenConns(1)) and a multi-connection read pool against the same
// WAL-mode file. WAL lets readers proceed while a writer commits; busy_timeout
// absorbs the brief writer/checkpoint contention that remains.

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

	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// journalMode is the WAL setting required by the blueprint.
	journalMode = "WAL"
	// busyTimeoutMillis is the writer contention wait.
	busyTimeoutMillis = 5000
	// readPoolSize bounds the read connections. WAL permits many readers;
	// four covers the admin pages plus a concurrent inspector query without
	// holding file handles open per CPU.
	readPoolSize = 4
)

// Option customizes Open.
type Option func(*Store)

// WithMetrics injects the process-wide registry so every write records
// goatuin_store_write_seconds.
func WithMetrics(metrics *observability.Metrics) Option {
	return func(s *Store) { s.metrics = metrics }
}

// WithClock injects the time source used for created/updated timestamps and
// retention cutoffs (tests pin it).
func WithClock(now func() time.Time) Option {
	return func(s *Store) { s.now = now }
}

// Store is the SQLite implementation of store.Store.
type Store struct {
	path string
	read *sql.DB
	// write is the single-connection pool every mutation goes through.
	write   *sql.DB
	metrics *observability.Metrics
	now     func() time.Time
}

var _ store.Store = (*Store)(nil)
var _ store.Retainer = (*Store)(nil)

// Open opens (creating if needed) the database at path and configures both
// pools. Migrate must be called before the data methods.
func Open(path string, options ...Option) (*Store, error) {
	if path == "" {
		return nil, errors.New("sqlite: empty database path")
	}

	s := &Store{
		path: path,
		now:  func() time.Time { return time.Now().UTC() },
	}
	for _, option := range options {
		if option != nil {
			option(s)
		}
	}

	dsn := dataSourceName(path)
	read, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open read pool: %w", err)
	}
	read.SetMaxOpenConns(readPoolSize)
	read.SetMaxIdleConns(readPoolSize)

	write, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = read.Close()
		return nil, fmt.Errorf("sqlite: open write pool: %w", err)
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)

	// Force one connection so a bad path or an unsupported pragma fails at
	// boot, not on the first request.
	if err := write.Ping(); err != nil {
		_ = read.Close()
		_ = write.Close()
		return nil, fmt.Errorf("sqlite: open %q: %w", path, err)
	}

	s.read = read
	s.write = write
	return s, nil
}

// dataSourceName builds the modernc DSN: a file URI carrying the per-connection
// pragmas. Pragmas set through the DSN apply to every pooled connection (they
// are connection-scoped state), unlike a one-off Exec on a random connection.
// The driver applies _busy_timeout before the other keys, so the timeout is in
// force even for the journal-mode switch.
func dataSourceName(path string) string {
	params := url.Values{}
	params.Set("_busy_timeout", strconv.Itoa(busyTimeoutMillis))
	params.Set("_journal_mode", journalMode)
	params.Set("_foreign_keys", "1")
	params.Set("_synchronous", "NORMAL")
	escaped := (&url.URL{Path: path}).EscapedPath()
	return "file:" + escaped + "?" + params.Encode()
}

// Migrate applies the embedded forward-only migration set.
func (s *Store) Migrate() error {
	defer s.observeWrite(time.Now())
	if err := store.Migrate(context.Background(), s.write); err != nil {
		return err
	}
	return nil
}

// Close releases both pools.
func (s *Store) Close() error {
	var readErr, writeErr error
	if s.read != nil {
		readErr = s.read.Close()
	}
	if s.write != nil {
		writeErr = s.write.Close()
	}
	return errors.Join(readErr, writeErr)
}

// Prune implements store.Retainer: it rolls raw usage into the daily aggregate
// before deleting it, then trims request_log by age and row count. Each step is
// independently best-effort within the sweep; the first failure aborts it.
func (s *Store) Prune(ctx context.Context, policy store.RetentionPolicy) (store.RetentionResult, error) {
	now := s.now()
	var result store.RetentionResult

	if policy.UsageRawMaxAge > 0 {
		rolledUp, deleted, err := s.pruneUsage(ctx, now.Add(-policy.UsageRawMaxAge))
		if err != nil {
			return result, err
		}
		result.UsageEventsRolledUp = rolledUp
		result.UsageEventsDeleted = deleted
	}

	if policy.RequestLogMaxAge > 0 || policy.RequestLogMaxRows > 0 {
		deleted, err := s.pruneRequestLog(ctx, now, policy)
		if err != nil {
			return result, err
		}
		result.RequestLogDeleted = deleted
	}

	return result, nil
}

// observeWrite records one write duration (goatuin_store_write_seconds).
func (s *Store) observeWrite(start time.Time) {
	if s.metrics == nil {
		return
	}
	s.metrics.ObserveStoreWrite(time.Since(start))
}

// millis converts a timestamp to the storage encoding (Unix milliseconds UTC).
func millis(value time.Time) int64 {
	return value.UTC().UnixMilli()
}

// fromMillis decodes the storage encoding.
func fromMillis(value int64) time.Time {
	return time.UnixMilli(value).UTC()
}

// wrap maps driver-level errors onto the store sentinels: no rows is
// ErrNotFound and a uniqueness violation is ErrConflict. Everything else is
// returned annotated with the operation.
func wrap(operation string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w", operation, store.ErrNotFound)
	}
	if isUniqueViolation(err) {
		return fmt.Errorf("%s: %w: %v", operation, store.ErrConflict, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}
