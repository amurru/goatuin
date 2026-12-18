package settings

import (
	"os"
	"path/filepath"
	"testing"
)

// dirsFixture builds a Dirs whose home is a temp directory, returning it plus
// the helper to create entries under it.
func dirsFixture(t *testing.T) (Dirs, func(rel string) string) {
	t.Helper()
	home := t.TempDir()
	return Dirs{Home: home}, func(rel string) string {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
}

func TestConfigPathPrecedence(t *testing.T) {
	t.Run("ATUIN_CONFIG_DIR wins", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		touch(".atuin/ai.toml")
		dirs.AtuinConfigDir = filepath.Join(dirs.Home, "custom")
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, "custom", "ai.toml"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("ATUIN_HOME wins over existing files", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		touch(".atuin/ai.toml")
		dirs.AtuinHome = filepath.Join(dirs.Home, "elsewhere")
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, "elsewhere", "ai.toml"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("a relative ATUIN_HOME is ignored", func(t *testing.T) {
		dirs, _ := dirsFixture(t)
		dirs.AtuinHome = "relative"
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, ".atuin", "ai.toml"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("existing ~/.atuin ai.toml", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		path := touch(".atuin/ai.toml")
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if got != path {
			t.Fatalf("got %q, want %q", got, path)
		}
	})

	t.Run("existing legacy ai.toml", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		path := touch(".config/atuin/ai.toml")
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if got != path {
			t.Fatalf("got %q, want %q", got, path)
		}
	})

	t.Run("default", func(t *testing.T) {
		dirs, _ := dirsFixture(t)
		got, err := dirs.ConfigPath("ai.toml")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, ".atuin", "ai.toml"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestDataDir(t *testing.T) {
	t.Run("ATUIN_HOME", func(t *testing.T) {
		dirs, _ := dirsFixture(t)
		dirs.AtuinHome = filepath.Join(dirs.Home, "atuin-home")
		got, err := dirs.DataDir()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, "atuin-home", "data"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("existing ~/.atuin/data", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		touch(".atuin/data/history.db")
		touch(".local/share/atuin/history.db")
		got, err := dirs.DataDir()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, ".atuin", "data"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("legacy fallback", func(t *testing.T) {
		dirs, touch := dirsFixture(t)
		touch(".local/share/atuin/history.db")
		got, err := dirs.DataDir()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, ".local", "share", "atuin"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("fresh install", func(t *testing.T) {
		dirs, _ := dirsFixture(t)
		got, err := dirs.DataDir()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dirs.Home, ".atuin", "data"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestLogsDir(t *testing.T) {
	dirs, _ := dirsFixture(t)
	got, err := dirs.LogsDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dirs.Home, ".atuin", "logs"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
