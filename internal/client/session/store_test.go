package session

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fileStat(path string) (os.FileMode, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode().Perm(), nil
}

func openTest(t *testing.T) *Store {
	t.Helper()
	store, err := OpenMemory(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func strPtr(value string) *string { return &value }

func TestMigrationsNameVCSRoot(t *testing.T) {
	store := openTest(t)
	columns, err := store.tableColumns(context.Background(), "sessions")
	if err != nil {
		t.Fatal(err)
	}
	if !columns["vcs_root"] || columns["git_root"] {
		t.Fatalf("columns = %v, want vcs_root and no git_root", columns)
	}
}

func TestCreateAndGetSession(t *testing.T) {
	ctx := context.Background()
	store := openTest(t)

	created, err := store.CreateSession(ctx, "s1", strPtr("/home/user/project"), strPtr("/home/user/project"))
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != "s1" || created.HeadID != nil || created.ArchivedAt != nil {
		t.Fatalf("created = %+v", created)
	}

	loaded, err := store.GetSession(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || loaded.ID != "s1" || *loaded.Directory != "/home/user/project" {
		t.Fatalf("loaded = %+v", loaded)
	}

	missing, err := store.GetSession(ctx, "nope")
	if err != nil || missing != nil {
		t.Fatalf("missing = %+v, err = %v", missing, err)
	}
}

func TestSessionPathsAreStoredAsData(t *testing.T) {
	ctx := context.Background()
	store := openTest(t)
	roots := []string{
		"/tmp/O'Brien %_ 日本語",
		`C:\Users\O'Brien\100%_ 日本語`,
		`\\server\share\O'Brien %_`,
		`\\?\C:\O'Brien %_\trailing. `,
		"/tmp/line\n tab\t trailing ",
		"/tmp/x') OR 1=1 --",
		"/tmp/x'); DROP TABLE sessions; --",
	}
	for index, root := range roots {
		id := "selected-" + string(rune('a'+index))
		if _, err := store.CreateSession(ctx, "outside-"+id, strPtr("/outside"), strPtr("/outside")); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateSession(ctx, id, strPtr(root), strPtr(root)); err != nil {
			t.Fatal(err)
		}

		loaded, err := store.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if *loaded.Directory != root || *loaded.VCSRoot != root {
			t.Fatalf("stored %q/%q, want %q", *loaded.Directory, *loaded.VCSRoot, root)
		}
		for _, pair := range [][2]*string{{strPtr(root), nil}, {nil, strPtr(root)}} {
			window := time.Hour
			found, err := store.FindResumableSession(ctx, pair[0], pair[1], &window)
			if err != nil {
				t.Fatal(err)
			}
			if found == nil || found.ID != id {
				t.Fatalf("find(%v, %v) = %+v, want %s", pair[0], pair[1], found, id)
			}
		}
	}

	window := time.Hour
	if found, err := store.FindResumableSession(ctx, nil, strPtr("/missing"), &window); err != nil || found != nil {
		t.Fatalf("find missing = %+v, err = %v", found, err)
	}
}

func TestFindResumableSessionWindow(t *testing.T) {
	ctx := context.Background()
	store := openTest(t)
	now := time.Unix(1_000_000, 0).UTC()
	store.WithClock(func() time.Time { return now })

	if _, err := store.CreateSession(ctx, "s1", strPtr("/project"), nil); err != nil {
		t.Fatal(err)
	}

	if found, err := store.FindResumableSession(ctx, strPtr("/project"), nil, nil); err != nil || found != nil {
		t.Fatalf("nil window must disable resume: %+v, %v", found, err)
	}

	window := time.Hour
	if found, err := store.FindResumableSession(ctx, strPtr("/project"), nil, &window); err != nil || found == nil || found.ID != "s1" {
		t.Fatalf("within window: %+v, %v", found, err)
	}

	now = now.Add(2 * time.Hour)
	if found, err := store.FindResumableSession(ctx, strPtr("/project"), nil, &window); err != nil || found != nil {
		t.Fatalf("outside window: %+v, %v", found, err)
	}

	now = now.Add(-2 * time.Hour)
	if err := store.ArchiveSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if found, err := store.FindResumableSession(ctx, strPtr("/project"), nil, &window); err != nil || found != nil {
		t.Fatalf("archived session resumed: %+v, %v", found, err)
	}
}

// TestConcurrentBranchesLoadApart: two terminals continue a session from e2,
// each appending its own branch; loading gives the branch written last.
func TestConcurrentBranchesLoadApart(t *testing.T) {
	cases := map[string]struct {
		appends  [][2]string
		expected []string
	}{
		"a last": {
			[][2]string{{"b3", "e2"}, {"a3", "e2"}, {"a4", "a3"}},
			[]string{"e1", "e2", "a3", "a4"},
		},
		"b last": {
			[][2]string{{"a3", "e2"}, {"b3", "e2"}, {"a4", "a3"}, {"b4", "b3"}},
			[]string{"e1", "e2", "b3", "b4"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := openTest(t)
			if _, err := store.CreateSession(ctx, "s1", strPtr("/tmp"), nil); err != nil {
				t.Fatal(err)
			}
			appendEvent := func(id string, parent *string) {
				t.Helper()
				if err := store.AppendEvent(ctx, "s1", id, parent, "inv1", "text", "{}"); err != nil {
					t.Fatal(err)
				}
			}
			appendEvent("e1", nil)
			appendEvent("e2", strPtr("e1"))
			for _, append := range tc.appends {
				appendEvent(append[0], strPtr(append[1]))
			}

			events, err := store.LoadEvents(ctx, "s1")
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, event := range events {
				ids = append(ids, event.ID)
			}
			if len(ids) != len(tc.expected) {
				t.Fatalf("ids = %v, want %v", ids, tc.expected)
			}
			for i := range ids {
				if ids[i] != tc.expected[i] {
					t.Fatalf("ids = %v, want %v", ids, tc.expected)
				}
			}
		})
	}
}

func TestMetadataUpsert(t *testing.T) {
	ctx := context.Background()
	store := openTest(t)
	if _, err := store.CreateSession(ctx, "s1", nil, nil); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := store.GetMetadata(ctx, "s1", "k"); err != nil || ok {
		t.Fatalf("missing metadata: ok=%v err=%v", ok, err)
	}
	if err := store.SetMetadata(ctx, "s1", "k", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMetadata(ctx, "s1", "k", "v2"); err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.GetMetadata(ctx, "s1", "k")
	if err != nil || !ok || value != "v2" {
		t.Fatalf("metadata = %q, ok=%v, err=%v", value, ok, err)
	}
}

// TestOpensUpstreamDatabase simulates an ai_sessions.db created by the Rust
// client: the pre-rename schema, sqlx bookkeeping, and conversation rows. The
// Go client must migrate the column, keep the data, and leave sqlx's table
// untouched.
func TestOpensUpstreamDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ai_sessions.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	upstreamDDL := []string{
		`CREATE TABLE sessions (
			id TEXT PRIMARY KEY, head_id TEXT, server_session_id TEXT, directory TEXT,
			git_root TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, archived_at INTEGER)`,
		`CREATE INDEX idx_sessions_git_root ON sessions(git_root)`,
		`CREATE TABLE session_events (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, parent_id TEXT, invocation_id TEXT NOT NULL,
			event_type TEXT NOT NULL, event_data TEXT NOT NULL, created_at INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id))`,
		`CREATE TABLE session_metadata (session_id TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL,
			updated_at INTEGER NOT NULL, PRIMARY KEY (session_id, key))`,
		`CREATE TABLE usage (user_key TEXT NOT NULL, snapshot TEXT NOT NULL, updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_key))`,
		`CREATE TABLE _sqlx_migrations (
			version BIGINT PRIMARY KEY, description TEXT NOT NULL, installed_on TIMESTAMP NOT NULL
				DEFAULT CURRENT_TIMESTAMP, success BOOLEAN NOT NULL, checksum BLOB NOT NULL,
			execution_time BIGINT NOT NULL)`,
		`INSERT INTO _sqlx_migrations VALUES (20260413000000, 'create ai sessions', CURRENT_TIMESTAMP, 1, x'00', 0)`,
		`INSERT INTO sessions (id, directory, git_root, created_at, updated_at)
			VALUES ('upstream-session', '/project', '/project', 100, 200)`,
		`INSERT INTO session_events VALUES ('e1', 'upstream-session', NULL, 'inv', 'user_message', '{"text":"hi"}', 100)`,
		`UPDATE sessions SET head_id = 'e1' WHERE id = 'upstream-session'`,
	}
	for _, statement := range upstreamDDL {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path, 2*time.Second)
	if err != nil {
		t.Fatalf("Open upstream DB: %v", err)
	}
	defer store.Close()

	columns, err := store.tableColumns(ctx, "sessions")
	if err != nil {
		t.Fatal(err)
	}
	if !columns["vcs_root"] || columns["git_root"] {
		t.Fatalf("columns = %v", columns)
	}

	loaded, err := store.GetSession(ctx, "upstream-session")
	if err != nil || loaded == nil || *loaded.VCSRoot != "/project" {
		t.Fatalf("loaded = %+v, err = %v", loaded, err)
	}
	events, err := store.LoadEvents(ctx, "upstream-session")
	if err != nil || len(events) != 1 || events[0].EventData != `{"text":"hi"}` {
		t.Fatalf("events = %+v, err = %v", events, err)
	}

	// Append from the Go client, then confirm sqlx's bookkeeping is intact.
	if err := store.AppendEvent(ctx, "upstream-session", "e2", strPtr("e1"), "inv", "text", "{}"); err != nil {
		t.Fatal(err)
	}
	raw, err = sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int64
	if err := raw.QueryRow(`SELECT version FROM _sqlx_migrations`).Scan(&version); err != nil {
		t.Fatalf("_sqlx_migrations was modified: %v", err)
	}
	if version != 20260413000000 {
		t.Fatalf("_sqlx_migrations version = %d", version)
	}

	info, err := fileStat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info != 0o600 {
		t.Fatalf("database mode = %o, want 600", info)
	}
}
