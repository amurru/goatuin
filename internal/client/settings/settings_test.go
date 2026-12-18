package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// noEnv is an empty environment for tests that do not exercise overrides.
func noEnv(string) (string, bool) { return "", false }

func load(t *testing.T, content string) Settings {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := loadFile(file, "/home/me/.atuin/data", noEnv)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return settings
}

func loadErr(t *testing.T, content string) error {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadFile(file, "/home/me/.atuin/data", noEnv)
	return err
}

func boolPtr(value bool) *bool { return &value }

// exampleUncommented switches on every commented-out `key = value` line,
// however many # it has, mirroring the upstream helper.
func exampleUncommented(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "ai.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		rest, ok := strings.CutPrefix(line, "#")
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, "#")
		rest = strings.TrimLeft(rest, " \t")
		key, _, setting := strings.Cut(rest, " = ")
		if setting && isSettingKey(key) {
			lines[i] = rest
		}
	}
	return strings.Join(lines, "\n")
}

func isSettingKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z') && r != '_' {
			return false
		}
	}
	return true
}

// statedDefaults is the tuple of defaults the example documents.
func statedDefaults(s Settings) [7]any {
	cap := func(value *bool) bool { return value == nil || *value }
	resume, ok := s.ResumeWindow()
	return [7]any{
		resume, ok,
		s.AI.Yolo,
		cap(s.AI.Tips),
		cap(s.AI.Capabilities.EnableHistorySearch),
		cap(s.AI.Capabilities.EnableFileTools),
		cap(s.AI.Capabilities.EnableCommandExecution),
	}
}

func TestExampleStatesRealDefaults(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "ai.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	example := load(t, string(raw))
	if example.AI.Endpoint == nil || example.AI.Endpoint.String() != "http://localhost:8080" {
		t.Fatalf("endpoint = %v", example.AI.Endpoint)
	}

	uncommented := load(t, exampleUncommented(t))
	if uncommented.AI.Model == nil || *uncommented.AI.Model != "llama" {
		t.Fatalf("the example's model key was not switched on: %v", uncommented.AI.Model)
	}
	if got, want := statedDefaults(uncommented), statedDefaults(example); got != want {
		t.Fatalf("defaults differ: uncommented %v, example %v", got, want)
	}
}

func TestReadsAtuinOldAITableKeysAtTopLevel(t *testing.T) {
	s := load(t, `endpoint = "http://localhost:8080"
model = "llama"
yolo = true
[opening]
send_cwd = true
[capabilities]
enable_file_tools = false
`)
	if s.AI.Endpoint == nil || s.AI.Endpoint.String() != "http://localhost:8080" {
		t.Fatalf("endpoint = %v", s.AI.Endpoint)
	}
	if s.AI.Model == nil || *s.AI.Model != "llama" {
		t.Fatalf("model = %v", s.AI.Model)
	}
	if !s.AI.Yolo {
		t.Fatal("yolo not read")
	}
	if s.AI.Opening.SendCwd == nil || !*s.AI.Opening.SendCwd {
		t.Fatal("opening.send_cwd not read")
	}
	if s.AI.Capabilities.EnableFileTools == nil || *s.AI.Capabilities.EnableFileTools {
		t.Fatal("capabilities.enable_file_tools not read")
	}
}

func TestRejectsAITableCopiedWithHeader(t *testing.T) {
	for name, content := range map[string]string{
		"whole table":   "[ai]\nendpoint = \"http://localhost:8080\"",
		"subtable only": "[ai.opening]\nsend_cwd = true",
	} {
		t.Run(name, func(t *testing.T) {
			err := loadErr(t, content)
			if err == nil || !strings.Contains(err.Error(), "without the `[ai]` header") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestHistoryDBPath(t *testing.T) {
	file := "/home/me/.atuin/ai.toml"
	dataDir := "/home/me/.atuin/data"
	relative := "history.db"
	absolute := "/srv/atuin/history.db"
	cases := map[string]struct {
		written *string
		want    string
	}{
		"default":             {nil, "/home/me/.atuin/data/history.db"},
		"absolute":            {&absolute, "/srv/atuin/history.db"},
		"relative to ai.toml": {&relative, "/home/me/.atuin/history.db"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, err := resolve(raw{HistoryDBPath: tc.written}, file, dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if s.HistoryDBPath != tc.want {
				t.Fatalf("history_db_path = %q, want %q", s.HistoryDBPath, tc.want)
			}
		})
	}
}

func TestConversationsLiveInAtuinsDataDir(t *testing.T) {
	for name, content := range map[string]string{
		"default":         "",
		"db_path ignored": "db_path = \"ai.db\"",
	} {
		t.Run(name, func(t *testing.T) {
			if got := load(t, content).AI.DBPath; got != "/home/me/.atuin/data/ai_sessions.db" {
				t.Fatalf("db path = %q", got)
			}
		})
	}
}

func TestSessionContinue(t *testing.T) {
	hour := time.Hour
	cases := map[string]struct {
		content string
		want    *time.Duration
	}{
		"default":       {"", &hour},
		"bare minutes":  {"session_continue_minutes = 5", durationPtr(5 * time.Minute)},
		"text":          {"session_continue_minutes = \"90s\"", durationPtr(90 * time.Second)},
		"human days":    {"session_continue_minutes = \"2days\"", durationPtr(48 * time.Hour)},
		"zero disables": {"session_continue_minutes = 0", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := load(t, tc.content).AI.SessionContinue
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("session continue = %v, want disabled", *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Fatalf("session continue = %v, want %v", got, *tc.want)
			}
		})
	}
}

func durationPtr(d time.Duration) *time.Duration { return &d }

func TestEnvOverrides(t *testing.T) {
	env := map[string]string{
		"ATUIN_AI__ENDPOINT": "http://localhost:9999",
		"ATUIN_AI__MODEL":    "other",
		"ATUIN_AI__CAPABILITIES__ENABLE_COMMAND_EXECUTION": "false",
		"ATUIN_AI__OPENING__SEND_LAST_COMMAND":             "true",
	}
	lookup := func(key string) (string, bool) { value, ok := env[key]; return value, ok }

	s, err := loadFile(filepath.Join(t.TempDir(), "ai.toml"), "/data", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if s.AI.Endpoint.String() != "http://localhost:9999" {
		t.Fatalf("endpoint = %v", s.AI.Endpoint)
	}
	if s.AI.Model == nil || *s.AI.Model != "other" {
		t.Fatalf("model = %v", s.AI.Model)
	}
	if s.AI.Capabilities.EnableCommandExecution == nil || *s.AI.Capabilities.EnableCommandExecution {
		t.Fatal("capability override not applied")
	}
	if s.AI.Opening.SendLastCommand == nil || !*s.AI.Opening.SendLastCommand {
		t.Fatal("opening override not applied")
	}
}

func TestInvalidEndpointFails(t *testing.T) {
	if err := loadErr(t, `endpoint = "localhost:8080"`); err == nil {
		t.Fatal("relative endpoint accepted")
	}
}

func TestNoEndpointErrorNamesAIToml(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ai.toml")
	err := NoEndpointError(file, dir)
	if !strings.Contains(err.Error(), "could not find ~/ai.toml") || !strings.Contains(err.Error(), "[ai] table") {
		t.Fatalf("err = %v", err)
	}
	if err := os.WriteFile(file, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	err = NoEndpointError(file, dir)
	if !strings.Contains(err.Error(), "sets no `endpoint`") {
		t.Fatalf("err = %v", err)
	}
}

func TestDisplayFromHome(t *testing.T) {
	cases := []struct{ path, home, want string }{
		{"/home/me/.atuin/ai.toml", "/home/me", "~/.atuin/ai.toml"},
		{"/etc/atuin/ai.toml", "/home/me", "/etc/atuin/ai.toml"},
		{"/home/meg/ai.toml", "/home/me", "/home/meg/ai.toml"},
		{"/home/me/ai.toml", "", "/home/me/ai.toml"},
	}
	for _, tc := range cases {
		if got := DisplayFromHome(tc.path, tc.home); got != tc.want {
			t.Errorf("DisplayFromHome(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
		}
	}
}
