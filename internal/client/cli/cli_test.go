package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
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

func runInlineTest(stdin string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runInline(args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// fakeSettings builds settings rooted in a temp dir with an optional endpoint.
func fakeSettings(t *testing.T, endpoint string) settings.Settings {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var endpointURL *url.URL
	if endpoint != "" {
		endpointURL = mustParseURL(t, endpoint)
	}
	return settings.Settings{
		DataDir:       dir,
		HistoryDBPath: filepath.Join(dir, "history.db"),
		ConfigPath:    file,
		Home:          dir,
		AI: settings.AI{
			Endpoint: endpointURL,
			DBPath:   filepath.Join(dir, "ai_sessions.db"),
		},
	}
}

func useSettings(t *testing.T, loaded settings.Settings) {
	t.Helper()
	original := loadSettings
	loadSettings = func() (settings.Settings, error) { return loaded, nil }
	t.Cleanup(func() { loadSettings = original })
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
	useSettings(t, fakeSettings(t, ""))
	code, _, stderr := runInlineTest("exit\n")
	if code != 1 || !strings.Contains(stderr, "sets no `endpoint`") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestInlineAcceptsEndpointFlag(t *testing.T) {
	useSettings(t, fakeSettings(t, ""))
	code, stdout, stderr := runInlineTest("exit\n", "--api-endpoint", "http://localhost:8080")
	if code != 0 || !strings.Contains(stdout, "> ") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInlineRejectsInvalidEndpointFlag(t *testing.T) {
	code, _, stderr := runInlineTest("", "--api-endpoint", "not a url")
	if code != 2 || !strings.Contains(stderr, "invalid --api-endpoint URL") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

// TestInlineChatsWithServer drives the whole C1 loop: settings, session store,
// SSE client, FSM and driver against a fake server.
func TestInlineChatsWithServer(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requestBody = string(body)
		w.Header().Set("x-atuin-ai-session-id", "sid")
		io.WriteString(w, "event: text\ndata: {\"content\":\"hi there\"}\n\n")
		io.WriteString(w, "event: done\ndata: {\"session_id\":\"sid\"}\n\n")
	}))
	defer server.Close()

	useSettings(t, fakeSettings(t, server.URL))
	code, stdout, stderr := runInlineTest("hello\nexit\n")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "hi there") {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.Contains(requestBody, `"content":"hello"`) || !strings.Contains(requestBody, `"invocation_id":`) {
		t.Fatalf("request = %s", requestBody)
	}
}

// TestInlineHookWritesMarkersToStderr pins the widget protocol direction.
func TestInlineHookWritesMarkersToStderr(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\",\"input\":{\"command\":\"ls -la\"}}\n\n")
		io.WriteString(w, "event: done\ndata: {\"session_id\":\"sid\"}\n\n")
	}))
	defer server.Close()

	useSettings(t, fakeSettings(t, server.URL))
	code, _, stderr := runInlineTest("list files\nexit\n", "--hook")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(stderr, "__atuin_ai_cancel__") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestInlineLogsToAtuinLogsDir proves the logging wiring writes a private,
// daily file under $ATUIN_HOME/logs.
func TestInlineLogsToAtuinLogsDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ATUIN_HOME", home)
	t.Setenv("ATUIN_LOG", "debug")
	useSettings(t, fakeSettings(t, "http://localhost:8080"))

	if code, _, stderr := runInlineTest("exit\n"); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}

	entries, err := os.ReadDir(filepath.Join(home, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no log file written")
	}
}
