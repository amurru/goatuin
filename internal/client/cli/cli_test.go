package cli

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/client/settings"
)

func run(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestVersion(t *testing.T) {
	code, stdout, _ := run("--version")
	if code != 0 || !strings.HasPrefix(stdout, "atuin-ai ") {
		t.Fatalf("code=%d stdout=%q", code, stdout)
	}
}

func TestInit(t *testing.T) {
	for _, shell := range []string{"zsh", "bash", "fish"} {
		code, stdout, _ := run("init", shell)
		if code != 0 {
			t.Fatalf("init %s exit %d", shell, code)
		}
		for _, marker := range []string{"__atuin_ai_execute__", "__atuin_ai_insert__", "__atuin_ai_print__", "__atuin_ai_cancel__"} {
			if !strings.Contains(stdout, marker) {
				t.Errorf("init %s is missing %s", shell, marker)
			}
		}
	}
}

func TestInitRejectsUnsupportedShell(t *testing.T) {
	code, _, stderr := run("init", "tcsh")
	if code != 2 || !strings.Contains(stderr, "unsupported shell") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestUnknownCommand(t *testing.T) {
	code, _, stderr := run("frobnicate")
	if code != 2 || !strings.Contains(stderr, "unrecognized subcommand") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestInlineRequiresEndpoint(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	original := loadSettings
	loadSettings = func() (settings.Settings, error) {
		return settings.Settings{ConfigPath: file, Home: dir}, nil
	}
	defer func() { loadSettings = original }()

	code, _, stderr := run("inline")
	if code != 1 || !strings.Contains(stderr, "sets no `endpoint`") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestInlineAcceptsEndpointFlag(t *testing.T) {
	original := loadSettings
	loadSettings = func() (settings.Settings, error) {
		return settings.Settings{ConfigPath: "/home/me/.atuin/ai.toml", Home: "/home/me"}, nil
	}
	defer func() { loadSettings = original }()

	code, _, stderr := run("inline", "--api-endpoint", "http://localhost:8080")
	if code != 1 || !strings.Contains(stderr, "agent loop is not implemented") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestInlineRejectsInvalidEndpointFlag(t *testing.T) {
	code, _, stderr := run("inline", "--api-endpoint", "not a url")
	if code != 2 || !strings.Contains(stderr, "invalid --api-endpoint URL") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

// TestInlineLogsToAtuinLogsDir proves the logging wiring writes a private,
// daily file under $ATUIN_HOME/logs.
func TestInlineLogsToAtuinLogsDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ATUIN_HOME", home)
	t.Setenv("ATUIN_LOG", "debug")

	original := loadSettings
	loadSettings = func() (settings.Settings, error) {
		return settings.Settings{
			ConfigPath: "/home/me/.atuin/ai.toml",
			Home:       "/home/me",
			AI:         settings.AI{Endpoint: mustParse(t, "http://localhost:8080")},
		}, nil
	}
	defer func() { loadSettings = original }()

	if code, _, _ := run("inline"); code != 1 {
		t.Fatalf("exit %d", code)
	}

	entries, err := os.ReadDir(filepath.Join(home, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no log file written")
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
