package history

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// rows are (command, cwd, session, hostname, timestamp).
var fixtureRows = []struct {
	command, cwd, session, hostname string
	timestamp                       int64
}{
	{"cargo test", "/repo", "s1", "box:me", 1},
	{"cargo build --release", "/repo/src", "s2", "box:me", 2},
	{"cargo test", "/repo/src", "s2", "other:me", 3},
	{"git push", "/repository", "s1", "box", 4},
	{"Cargo.toml edit", "/", "s3", "other:me", 5},
	{"echo 100%_done", "/", "s3", "box:me", 6},
}

// openFixture creates an Atuin-shaped history database with the fixture rows
// plus a deleted row, and opens it read-only.
func openFixture(t *testing.T) *DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE history (id text primary key, timestamp integer not null,
		duration integer not null, exit integer not null, command text not null, cwd text not null,
		session text not null, hostname text not null, deleted_at integer, author text, intent text,
		shell text, author_kind integer)`); err != nil {
		t.Fatal(err)
	}
	for i, row := range fixtureRows {
		if _, err := raw.Exec(`INSERT INTO history (id, timestamp, duration, exit, command, cwd, session, hostname)
			VALUES (?, ?, 1, 0, ?, ?, ?, ?)`, "id"+string(rune('0'+i)), row.timestamp, row.command, row.cwd, row.session, row.hostname); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO history (id, timestamp, duration, exit, command, cwd, session, hostname, deleted_at)
		VALUES ('gone', 9, 1, 0, 'cargo deleted', '/', 's1', 'box:me', 9)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(context.Background(), path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func fixtureContext() Context {
	root := "/repo"
	return Context{Session: "s1", Cwd: "/repo/src", Host: "Box", VCSRoot: &root}
}

func commands(results []History) []string {
	out := make([]string, len(results))
	for i, result := range results {
		out[i] = result.Command
	}
	return out
}

func TestSearch(t *testing.T) {
	cases := map[string]struct {
		mode   SearchMode
		filter FilterMode
		query  string
		want   []string
	}{
		"global and case insensitive": {FullText, Global, "cargo", []string{"Cargo.toml edit", "cargo test", "cargo build --release"}},
		"smart case":                  {FullText, Global, "Cargo", []string{"Cargo.toml edit"}},
		"terms are anded":             {FullText, Global, "cargo release", []string{"cargo build --release"}},
		"fuzzy":                       {Fuzzy, Global, "gtps", []string{"git push"}},
		"like wildcards are literal":  {FullText, Global, "0%_", []string{"echo 100%_done"}},
		"host is case insensitive and matches bare hosts": {FullText, Host, "", []string{"echo 100%_done", "git push", "cargo build --release", "cargo test"}},
		"session":                  {FullText, Session, "", []string{"git push", "cargo test"}},
		"directory":                {FullText, Directory, "cargo", []string{"cargo test", "cargo build --release"}},
		"workspace skips siblings": {FullText, Workspace, "", []string{"cargo test", "cargo build --release"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db := openFixture(t)
			results, err := db.Search(context.Background(), tc.mode, tc.filter, fixtureContext(), tc.query, 10)
			if err != nil {
				t.Fatal(err)
			}
			got := commands(results)
			if len(got) != len(tc.want) {
				t.Fatalf("results = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("results = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestSearchKeepsEachCommandsNewestRun(t *testing.T) {
	db := openFixture(t)
	results, err := db.Search(context.Background(), FullText, Global, fixtureContext(), "cargo test", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Cwd != "/repo/src" {
		t.Fatalf("results = %+v", results)
	}
}

func TestLastSkipsDeletedCommands(t *testing.T) {
	db := openFixture(t)
	last, err := db.Last(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if last == nil || last.Command != "echo 100%_done" {
		t.Fatalf("last = %+v", last)
	}
}

func TestFuzzyRanksTheTightestMatchFirst(t *testing.T) {
	newestFirst := []History{
		{Command: "ffmpeg -i in.mkv out.mkv # convert later to av1"},
		{Command: "ffmpeg -c:v av1 x"},
	}
	ranked := RankFuzzy("ffmpeg av1", newestFirst)
	if got := commands(ranked); got[0] != "ffmpeg -c:v av1 x" || got[1] != "ffmpeg -i in.mkv out.mkv # convert later to av1" {
		t.Fatalf("ranked = %v", got)
	}
}

func TestFuzzySortsANonMatchLast(t *testing.T) {
	ranked := RankFuzzy("screen", []History{{Command: "hello"}, {Command: "screen"}})
	if got := commands(ranked); got[0] != "screen" || got[1] != "hello" {
		t.Fatalf("ranked = %v", got)
	}
}

func TestIsAgent(t *testing.T) {
	agent := AuthorAgent
	user := AuthorUser
	cases := map[string]struct {
		kind     *AuthorKind
		author   string
		hostname string
		want     bool
	}{
		"recorded agent":               {&agent, "anyone", "box:me", true},
		"recorded user":                {&user, "claude-code", "box:me", false},
		"known agent name":             {nil, "codex", "box:me", true},
		"user named like an agent":     {nil, "pi", "box:pi", false},
		"legacy host named like agent": {nil, "pi", "pi:unknown-user", false},
		"unknown name":                 {nil, "deploy-bot", "box:me", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := History{AuthorKind: tc.kind, Author: tc.author, Hostname: tc.hostname}
			if got := h.IsAgent(); got != tc.want {
				t.Fatalf("IsAgent = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpenMissingDatabaseFailsAndCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := Open(context.Background(), path, time.Second); err == nil {
		t.Fatal("Open created a missing database")
	}
	if exists(path) {
		t.Fatal("Open created the file")
	}
}
