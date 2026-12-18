package snapshots

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
