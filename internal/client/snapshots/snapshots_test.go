package snapshots

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizePath(t *testing.T) {
	cases := map[string]string{
		"/Users/me/.config/atuin/config.toml": "Users%2Fme%2F.config%2Fatuin%2Fconfig.toml",
		"/data/100%done/file.txt":             "data%2F100%25done%2Ffile.txt",
		"relative/path.txt":                   "relative%2Fpath.txt",
	}
	for input, want := range cases {
		if got := SanitizePath(input); got != want {
			t.Errorf("SanitizePath(%q) = %q, want %q", input, got, want)
		}
	}

	if SanitizePath("/foo/bar-baz") == SanitizePath("/foo/bar/baz") {
		t.Error("similar paths collide")
	}

	windows := SanitizePath(`C:\Users\me\config.toml`)
	if strings.Contains(windows, `\`) || strings.HasPrefix(windows, "C:") {
		t.Errorf("windows path = %q", windows)
	}
	if !strings.Contains(windows, "Users") || !strings.Contains(windows, "config.toml") {
		t.Errorf("windows path = %q", windows)
	}

	unix := SanitizePath("/home/user/file.txt")
	if strings.Contains(unix, "/") {
		t.Errorf("unix path is not flat: %q", unix)
	}
}

func TestAtomicWrite(t *testing.T) {
	t.Run("creates the file", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "test.txt")
		if err := AtomicWriteFile(target, []byte("hello world")); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(target); string(data) != "hello world" {
			t.Fatalf("content = %q", data)
		}
	})

	t.Run("overwrites", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "test.txt")
		if err := os.WriteFile(target, []byte("old content"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := AtomicWriteFile(target, []byte("new content")); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(target); string(data) != "new content" {
			t.Fatalf("content = %q", data)
		}
	})

	t.Run("creates parent dirs", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "sub", "dir", "test.txt")
		if err := AtomicWriteFile(target, []byte("nested")); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(target); string(data) != "nested" {
			t.Fatalf("content = %q", data)
		}
	})

	t.Run("preserves permissions", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "test.txt")
		if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AtomicWriteFile(target, []byte("updated")); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(target)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o", info.Mode().Perm())
		}
	})
}

func openStore(t *testing.T) (*Store, string) {
	t.Helper()
	sessionDir := filepath.Join(t.TempDir(), "session-abc")
	store, err := Open(sessionDir)
	if err != nil {
		t.Fatal(err)
	}
	return store, sessionDir
}

func TestSnapshotStore(t *testing.T) {
	t.Run("another session starts with no snapshots", func(t *testing.T) {
		store, sessionDir := openStore(t)
		filePath := "/Users/me/.config/foo.toml"
		if _, err := store.EnsureSnapshot(filePath, []byte("old")); err != nil {
			t.Fatal(err)
		}
		next, err := store.ForSession("session-def")
		if err != nil {
			t.Fatal(err)
		}
		if next.HasSnapshot(filePath) {
			t.Fatal("new session saw the old snapshot")
		}
		created, err := next.EnsureSnapshot(filePath, []byte("newer"))
		if err != nil || !created {
			t.Fatalf("created = %v, err = %v", created, err)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(sessionDir), "session-def", "manifest.json")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("creates file and manifest", func(t *testing.T) {
		store, sessionDir := openStore(t)
		filePath := "/Users/me/.config/foo.toml"
		created, err := store.EnsureSnapshot(filePath, []byte("[key]\nval = 1\n"))
		if err != nil || !created {
			t.Fatalf("created = %v, err = %v", created, err)
		}
		if !store.HasSnapshot(filePath) {
			t.Fatal("snapshot not recorded")
		}
		expected := filepath.Join(sessionDir, "Users%2Fme%2F.config%2Ffoo.toml")
		if data, _ := os.ReadFile(expected); string(data) != "[key]\nval = 1\n" {
			t.Fatalf("snapshot content = %q", data)
		}

		manifestData, err := os.ReadFile(filepath.Join(sessionDir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var manifest map[string]any
		if err := json.Unmarshal(manifestData, &manifest); err != nil {
			t.Fatal(err)
		}
		files := manifest["files"].(map[string]any)
		if len(files) != 1 {
			t.Fatalf("files = %v", files)
		}
		entry := files["Users%2Fme%2F.config%2Ffoo.toml"].(map[string]any)
		if entry["original_path"] != filePath || entry["size_bytes"].(float64) != 14 {
			t.Fatalf("entry = %v", entry)
		}
		if at := entry["snapshot_at"].(string); len(at) != 20 || !strings.HasSuffix(at, "Z") {
			t.Fatalf("snapshot_at = %q", at)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		store, sessionDir := openStore(t)
		path := "/etc/hosts"
		first, err := store.EnsureSnapshot(path, []byte("first content"))
		if err != nil || !first {
			t.Fatalf("first = %v, err = %v", first, err)
		}
		second, err := store.EnsureSnapshot(path, []byte("different content"))
		if err != nil || second {
			t.Fatalf("second = %v, err = %v", second, err)
		}
		if data, _ := os.ReadFile(filepath.Join(sessionDir, "etc%2Fhosts")); string(data) != "first content" {
			t.Fatalf("snapshot content = %q", data)
		}
	})

	t.Run("loads an existing manifest", func(t *testing.T) {
		store, sessionDir := openStore(t)
		if _, err := store.EnsureSnapshot("/etc/hosts", []byte("127.0.0.1")); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(sessionDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reopened.HasSnapshot("/etc/hosts") {
			t.Fatal("manifest not loaded")
		}
		created, err := reopened.EnsureSnapshot("/etc/hosts", []byte("new content"))
		if err != nil || created {
			t.Fatalf("created = %v, err = %v", created, err)
		}
	})

	t.Run("multiple files", func(t *testing.T) {
		store, sessionDir := openStore(t)
		if _, err := store.EnsureSnapshot("/etc/hosts", []byte("hosts content")); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureSnapshot("/Users/me/.bashrc", []byte("bashrc content")); err != nil {
			t.Fatal(err)
		}
		if !store.HasSnapshot("/etc/hosts") || !store.HasSnapshot("/Users/me/.bashrc") {
			t.Fatal("missing snapshots")
		}
		if store.HasSnapshot("/nonexistent") {
			t.Fatal("phantom snapshot")
		}
		for _, name := range []string{"etc%2Fhosts", "Users%2Fme%2F.bashrc"} {
			if _, err := os.Stat(filepath.Join(sessionDir, name)); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func fixedClock(at time.Time) func() time.Time {
	return func() time.Time { return at }
}

func TestEntries(t *testing.T) {
	store, _ := openStore(t)
	at := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	store.WithClock(fixedClock(at))

	if _, err := store.EnsureSnapshot("/work/b.go", []byte("bb")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureSnapshot("/work/a.go", []byte("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureTombstone("/work/new.go"); err != nil {
		t.Fatal(err)
	}

	entries := store.Entries()
	if len(entries) != 3 {
		t.Fatalf("entries = %v", entries)
	}
	wantPaths := []string{"/work/a.go", "/work/b.go", "/work/new.go"}
	for i, entry := range entries {
		if entry.OriginalPath != wantPaths[i] {
			t.Fatalf("entry %d path = %q, want %q", i, entry.OriginalPath, wantPaths[i])
		}
		if !entry.SnapshotAt.Equal(at) {
			t.Fatalf("entry %d time = %v, want %v", i, entry.SnapshotAt, at)
		}
	}
	if entries[0].SizeBytes != 1 || entries[1].SizeBytes != 2 || entries[2].SizeBytes != 0 {
		t.Fatalf("sizes = %d, %d, %d", entries[0].SizeBytes, entries[1].SizeBytes, entries[2].SizeBytes)
	}
	if entries[0].Created || entries[1].Created || !entries[2].Created {
		t.Fatalf("created flags = %v, %v, %v", entries[0].Created, entries[1].Created, entries[2].Created)
	}
}

func TestRestore(t *testing.T) {
	t.Run("writes the snapshot back over later changes", func(t *testing.T) {
		store, _ := openStore(t)
		path := filepath.Join(t.TempDir(), "config.toml")
		original := []byte("[key]\nvalue = 1\n")
		if err := os.WriteFile(path, original, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureSnapshot(path, original); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("broken by the agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := store.Restore(path); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(path); string(data) != string(original) {
			t.Fatalf("content = %q", data)
		}
	})

	t.Run("missing snapshot file", func(t *testing.T) {
		store, _ := openStore(t)
		path := filepath.Join(t.TempDir(), "gone.txt")
		if _, err := store.EnsureSnapshot(path, []byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(store.SessionDir(), SanitizePath(path))); err != nil {
			t.Fatal(err)
		}
		if err := store.Restore(path); err == nil {
			t.Fatal("restored without a snapshot file")
		}
	})

	t.Run("unknown path", func(t *testing.T) {
		store, _ := openStore(t)
		if err := store.Restore("/not/snapshotted"); err == nil {
			t.Fatal("restored an unknown path")
		}
	})

	t.Run("created file is removed", func(t *testing.T) {
		store, _ := openStore(t)
		path := filepath.Join(t.TempDir(), "new.txt")
		created, err := store.EnsureTombstone(path)
		if err != nil || !created {
			t.Fatalf("created = %v, err = %v", created, err)
		}
		if again, err := store.EnsureTombstone(path); err != nil || again {
			t.Fatalf("second tombstone = %v, err = %v", again, err)
		}
		if err := os.WriteFile(path, []byte("written by the agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := store.Restore(path); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("file still exists: %v", err)
		}
		// Restoring again is a no-op, not an error.
		if err := store.Restore(path); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReadSnapshot(t *testing.T) {
	store, _ := openStore(t)
	path := "/work/file.go"
	if _, err := store.EnsureSnapshot(path, []byte("content")); err != nil {
		t.Fatal(err)
	}
	if content, err := store.ReadSnapshot(path); err != nil || string(content) != "content" {
		t.Fatalf("content = %q, err = %v", content, err)
	}
	if _, err := store.ReadSnapshot("/work/other.go"); err == nil {
		t.Fatal("read an unknown path")
	}
	if _, err := store.EnsureTombstone("/work/created.go"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadSnapshot("/work/created.go"); !errors.Is(err, ErrCreated) {
		t.Fatalf("created read err = %v", err)
	}
}

func TestRestoreAll(t *testing.T) {
	store, _ := openStore(t)
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	store.WithClock(fixedClock(at))

	dir := t.TempDir()
	first := filepath.Join(dir, "first.txt")
	second := filepath.Join(dir, "second.txt")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.EnsureSnapshot(first, []byte("original")); err != nil {
		t.Fatal(err)
	}
	store.WithClock(fixedClock(at.Add(time.Hour)))
	if _, err := store.EnsureSnapshot(second, []byte("original")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	restored, failures := store.RestoreAll()
	if len(failures) != 0 {
		t.Fatalf("failures = %v", failures)
	}
	if len(restored) != 2 || restored[0] != second || restored[1] != first {
		t.Fatalf("restored = %v, want newest first", restored)
	}
	for _, path := range []string{first, second} {
		if data, _ := os.ReadFile(path); string(data) != "original" {
			t.Fatalf("%s content = %q", path, data)
		}
	}

	// A missing snapshot file fails only that entry.
	if err := os.Remove(filepath.Join(store.SessionDir(), SanitizePath(first))); err != nil {
		t.Fatal(err)
	}
	restored, failures = store.RestoreAll()
	if len(restored) != 1 || len(failures) != 1 {
		t.Fatalf("restored = %v, failures = %v", restored, failures)
	}
}

func TestPruneSessions(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	openSession := func(name string, at time.Time) *Store {
		store, err := Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return store.WithClock(fixedClock(at))
	}

	old := openSession("old-session", now.Add(-40*24*time.Hour))
	if _, err := old.EnsureSnapshot("/work/old.go", []byte("old")); err != nil {
		t.Fatal(err)
	}
	recent := openSession("recent-session", now.Add(-24*time.Hour))
	if _, err := recent.EnsureSnapshot("/work/recent.go", []byte("recent")); err != nil {
		t.Fatal(err)
	}
	current := openSession("current-session", now.Add(-60*24*time.Hour))
	if _, err := current.EnsureSnapshot("/work/current.go", []byte("current")); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(root, "corrupt-session")
	if err := os.MkdirAll(corrupt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corrupt, "manifest.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Age the directories themselves, so only the manifest times or the
	// parse guard decide.
	aged := now.Add(-40 * 24 * time.Hour)
	for _, dir := range []string{"old-session", "current-session", "corrupt-session"} {
		if err := os.Chtimes(filepath.Join(root, dir), aged, aged); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := current.WithClock(fixedClock(now)).PruneSessions(DefaultRetention)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != filepath.Join(root, "old-session") {
		t.Fatalf("removed = %v", removed)
	}
	for _, name := range []string{"recent-session", "current-session", "corrupt-session"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("%s was pruned: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "old-session")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old session still exists: %v", err)
	}
}
