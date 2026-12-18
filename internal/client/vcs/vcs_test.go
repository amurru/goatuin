package vcs

import (
	"os"
	"path/filepath"
	"testing"
)

func subdir(t *testing.T, root string) string {
	t.Helper()
	deep := filepath.Join(root, "src", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	return deep
}

func makeGitRepo(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func makeGitWorktree(t *testing.T, root, main, name string) {
	t.Helper()
	gitDir := filepath.Join(main, ".git", "worktrees", name)
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+gitDir), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRoot(t *testing.T) {
	t.Run("git repo resolves to its root", func(t *testing.T) {
		root := t.TempDir()
		makeGitRepo(t, root)
		got, ok := Root(subdir(t, root))
		if !ok || got != root {
			t.Fatalf("Root = %q, %v; want %q", got, ok, root)
		}
	})

	t.Run("git worktree resolves to the main repo", func(t *testing.T) {
		tmp := t.TempDir()
		main := filepath.Join(tmp, "main")
		makeGitRepo(t, main)
		worktree := filepath.Join(tmp, "worktree")
		makeGitWorktree(t, worktree, main, "worktree")

		want, err := filepath.EvalSymlinks(main)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := Root(subdir(t, worktree))
		if !ok || got != want {
			t.Fatalf("Root = %q, %v; want %q", got, ok, want)
		}
	})

	t.Run("jj workspace resolves to its root", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".jj", "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, ok := Root(subdir(t, root))
		if !ok || got != root {
			t.Fatalf("Root = %q, %v; want %q", got, ok, root)
		}
	})

	t.Run("the nearest repository wins", func(t *testing.T) {
		root := t.TempDir()
		makeGitRepo(t, root)
		inner := filepath.Join(root, "vendor", "dep")
		makeGitRepo(t, inner)
		got, ok := Root(subdir(t, inner))
		if !ok || got != inner {
			t.Fatalf("Root = %q, %v; want %q", got, ok, inner)
		}
	})

	t.Run("outside a repository there is none", func(t *testing.T) {
		if got, ok := Root(subdir(t, t.TempDir())); ok {
			t.Fatalf("Root = %q, want none", got)
		}
	})
}
