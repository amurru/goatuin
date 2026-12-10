package sqlite

// Store lifecycle tests (P3-01/P3-02 acceptance): WAL + busy_timeout are in
// effect on both pools, schema v1 introspects as specified, a second Migrate is
// a no-op, and concurrent read/write is clean under -race.

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/store"
)

func TestOpenConfiguresWALAndBusyTimeout(t *testing.T) {
	st := openTestStore(t)

	var (
		mode    string
		timeout int
	)
	if err := st.read.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("read pool journal_mode = %q, want wal", mode)
	}
	if err := st.read.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if timeout != busyTimeoutMillis {
		t.Fatalf("read pool busy_timeout = %d, want %d", timeout, busyTimeoutMillis)
	}

	if err := st.write.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("write journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("write pool journal_mode = %q, want wal", mode)
	}
	if err := st.write.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("write busy_timeout: %v", err)
	}
	if timeout != busyTimeoutMillis {
		t.Fatalf("write pool busy_timeout = %d, want %d", timeout, busyTimeoutMillis)
	}
}

func TestSchemaIntrospection(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	expectedTables := map[string][]string{
		"users": {"id", "username", "password_phc", "created_at", "updated_at"},
		"admin_sessions": {
			"id", "user_id", "token_hash", "created_at", "expires_at", "csrf_token", "user_agent",
		},
		"request_log": {
			"id", "trace_id", "session_id", "invocation_id", "model_alias", "model_id", "protocol",
			"client_version", "started_at", "duration_ms", "ttft_ms", "outcome", "error_code",
			"error_detail", "prompt_sha256", "request_payload", "response_payload",
		},
		"turns": {
			"id", "request_id", "iteration", "llm_duration_ms", "ttft_ms", "tool_names_json",
			"input_tokens", "output_tokens", "cached_tokens", "cache_creation_tokens",
		},
		"usage_events": {
			"id", "ts", "model_alias", "input_tokens", "output_tokens", "cached_tokens",
			"cache_creation_tokens", "provider_cost_micros",
		},
		"usage_daily": {
			"day", "model_alias", "input_tokens", "output_tokens", "cached_tokens",
			"cache_creation_tokens", "provider_cost_micros",
		},
		"playground_conversations": {"id", "title", "created_at", "updated_at"},
		"playground_messages":      {"id", "conversation_id", "role", "content", "created_at"},
	}

	for table, columns := range expectedTables {
		var name string
		err := st.read.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("table %q missing: %v", table, err)
		}

		rows, err := st.read.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatalf("columns of %q: %v", table, err)
		}
		present := make(map[string]bool)
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				t.Fatalf("scan column of %q: %v", table, err)
			}
			present[column] = true
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close columns of %q: %v", table, err)
		}
		for _, column := range columns {
			if !present[column] {
				t.Errorf("table %q missing column %q", table, column)
			}
		}
	}
}

func TestMigrateSecondBootIsNoop(t *testing.T) {
	st := openTestStore(t)
	before := countRows(t, st, `SELECT COUNT(*) FROM schema_migrations`)

	if err := st.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	after := countRows(t, st, `SELECT COUNT(*) FROM schema_migrations`)
	if after != before {
		t.Fatalf("schema_migrations rows after second boot = %d, want %d", after, before)
	}
	if before != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3 (schema v3)", before)
	}
}

func TestConcurrentReadWrite(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	const iterations = 60
	start := time.Now().UTC().Add(-time.Hour)

	var wg sync.WaitGroup
	failures := make(chan error, 2)
	wg.Add(2)

	go func() {
		defer wg.Done()
		for index := 0; index < iterations; index++ {
			err := st.Insert(ctx, store.UsageEvent{
				TS:          start.Add(time.Duration(index) * time.Second),
				ModelAlias:  "model",
				InputTokens: index, OutputTokens: 1,
			})
			if err != nil {
				failures <- err
				return
			}
		}
	}()

	go func() {
		defer wg.Done()
		for index := 0; index < iterations; index++ {
			if _, err := st.DailyAggregate(ctx, time.Time{}); err != nil {
				failures <- err
				return
			}
			if _, err := st.ListRecent(ctx, store.RequestFilter{}); err != nil {
				failures <- err
				return
			}
		}
	}()

	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatalf("concurrent access failed: %v", err)
	}

	if got := countRows(t, st, `SELECT COUNT(*) FROM usage_events`); got != iterations {
		t.Fatalf("usage_events rows = %d, want %d", got, iterations)
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("Open(\"\") succeeded, want an error")
	}
}

// TestWritesRecordStoreWriteSeconds proves the P2-05 family now has its
// producer: writes through the store land in goatuin_store_write_seconds,
// reads do not.
func TestWritesRecordStoreWriteSeconds(t *testing.T) {
	metrics := observability.NewMetrics(observability.MetricsOptions{Version: "test"})
	st, err := Open(filepath.Join(t.TempDir(), "metrics.db"), WithMetrics(metrics))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	afterMigrate := storeWriteCount(t, metrics.Text())
	if afterMigrate == 0 {
		t.Fatal("Migrate recorded no store write")
	}

	if _, err := st.DailyAggregate(context.Background(), time.Time{}); err != nil {
		t.Fatalf("DailyAggregate: %v", err)
	}
	if afterRead := storeWriteCount(t, metrics.Text()); afterRead != afterMigrate {
		t.Fatalf("a read recorded a store write: %d -> %d", afterMigrate, afterRead)
	}

	if err := st.Insert(context.Background(), store.UsageEvent{ModelAlias: "m"}); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if afterWrite := storeWriteCount(t, metrics.Text()); afterWrite != afterMigrate+1 {
		t.Fatalf("write count = %d, want %d", afterWrite, afterMigrate+1)
	}
}

// storeWriteCount extracts the goatuin_store_write_seconds histogram count.
func storeWriteCount(t *testing.T, text string) uint64 {
	t.Helper()
	const prefix = "goatuin_store_write_seconds_count "
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			value, err := strconv.ParseUint(strings.TrimPrefix(line, prefix), 10, 64)
			if err != nil {
				t.Fatalf("parse store write count %q: %v", line, err)
			}
			return value
		}
	}
	return 0
}

func TestOpenCreatesMissingDirectoriesOnlyWhenPresent(t *testing.T) {
	// A path inside an existing temp dir opens; a path in a missing directory
	// fails at boot rather than at the first request.
	path := filepath.Join(t.TempDir(), "nested", "missing", "goatuin.db")
	if _, err := Open(path); err == nil {
		t.Fatal("Open in a missing directory succeeded, want an error")
	}
}
