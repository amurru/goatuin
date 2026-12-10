package admin

// Config-editor tests (P3-07 acceptance, D15): byte-identical round trip,
// placeholder edits, literal-header warnings, line-referenced rejections with
// the disk untouched, crash safety, the 1 MiB bound, stale forms, and the
// saved catalog reaching the dashboard through the reload hook.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
)

// editorConfig is a valid configuration with a comment, an unknown key, and an
// inline secret - the round-trip fixture.
const editorConfig = `# keep this comment
schema_version = 1
endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-editor-inline" # trailing comment
default_model = "canned"
unknown_section_note = "preserved"

[[models]]
alias = "canned"
model = "canned"
`

// editorEnv is the admin shell plus a live config snapshot and the real shared
// reload path, so a save behaves like production without an HTTP server.
type editorEnv struct {
	*shellEnv
	path    string
	mu      sync.Mutex
	current *appconfig.Config
	reloads int
}

func newEditorEnv(t *testing.T, content string) *editorEnv {
	t.Helper()
	env := &editorEnv{path: filepath.Join(t.TempDir(), "config.toml")}
	if err := os.WriteFile(env.path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := appconfig.Load(env.path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	env.current = cfg
	env.shellEnv = newShellEnv(t, func(options *AppOptions) {
		options.Config = func() *appconfig.Config {
			env.mu.Lock()
			defer env.mu.Unlock()
			return env.current
		}
		options.Reload = func() (*appconfig.ReloadResult, error) {
			env.mu.Lock()
			current := env.current
			env.mu.Unlock()
			result, err := appconfig.Reload(env.path, current)
			if err != nil {
				return nil, err
			}
			env.mu.Lock()
			env.current = result.Config
			env.reloads++
			env.mu.Unlock()
			return result, nil
		}
	})
	env.login(t)
	return env
}

func (env *editorEnv) reloadCount() int {
	env.mu.Lock()
	defer env.mu.Unlock()
	return env.reloads
}

var (
	editorTextareaPattern    = regexp.MustCompile(`(?s)<textarea name="config"[^>]*>(.*?)</textarea>`)
	editorFingerprintPattern = regexp.MustCompile(`name="fingerprint" value="([0-9a-f]+)"`)
)

// editorForm reads the rendered masked text and fingerprint.
func editorForm(t *testing.T, body string) (text, fingerprint string) {
	t.Helper()
	textarea := editorTextareaPattern.FindStringSubmatch(body)
	if textarea == nil {
		t.Fatalf("no config textarea in body:\n%s", body)
	}
	fingerprintField := editorFingerprintPattern.FindStringSubmatch(body)
	if fingerprintField == nil {
		t.Fatalf("no fingerprint field in body:\n%s", body)
	}
	return html.UnescapeString(textarea[1]), fingerprintField[1]
}

// loadEditor GETs the config page and returns the masked text and fingerprint.
func (env *editorEnv) loadEditor(t *testing.T) (text, fingerprint string) {
	t.Helper()
	response := env.get(t, "/admin/config")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/config = %d, want 200 (body:\n%s)", response.StatusCode, body)
	}
	return editorForm(t, body)
}

// save POSTs the editor form with the session CSRF token.
func (env *editorEnv) save(t *testing.T, text, fingerprint string) (status int, body string) {
	t.Helper()
	response := env.postForm(t, "/admin/config", url.Values{
		"csrf_token":  {env.sessionCSRF(t)},
		"config":      {text},
		"fingerprint": {fingerprint},
	})
	return response.StatusCode, readShellBody(t, response)
}

// fileState is the (mtime, sha256) pair the rejection tests assert unchanged.
func fileState(t *testing.T, path string) (time.Time, string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return info.ModTime(), hex.EncodeToString(sum[:])
}

func assertFileUnchanged(t *testing.T, path string, mtime time.Time, hash string) {
	t.Helper()
	gotMtime, gotHash := fileState(t, path)
	if gotHash != hash {
		t.Fatalf("file content changed: %s -> %s", hash, gotHash)
	}
	if !gotMtime.Equal(mtime) {
		t.Fatalf("file mtime changed: %s -> %s", mtime, gotMtime)
	}
}

// TestConfigEditorRoundTrip: the masked form saves back to the exact original
// bytes, and the page never renders the inline secret.
func TestConfigEditorRoundTrip(t *testing.T) {
	env := newEditorEnv(t, editorConfig)

	text, fingerprint := env.loadEditor(t)
	if !strings.Contains(text, "«secret:0»") {
		t.Fatalf("masked text has no placeholder:\n%s", text)
	}
	response := env.get(t, "/admin/config")
	body := readShellBody(t, response)
	if strings.Contains(body, "sk-editor-inline") {
		t.Fatalf("the config page rendered the inline secret:\n%s", body)
	}

	status, body := env.save(t, text, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Configuration saved and reloaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}

	saved, err := os.ReadFile(env.path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if string(saved) != editorConfig {
		t.Fatalf("round trip is not byte-identical.\ngot:\n%s\nwant:\n%s", saved, editorConfig)
	}
	if env.reloadCount() != 1 {
		t.Fatalf("reloads = %d, want 1", env.reloadCount())
	}
}

// TestConfigEditorEnvReplacementSaves: a placeholder edited to an env reference
// saves and the reload resolves it.
func TestConfigEditorEnvReplacementSaves(t *testing.T) {
	const envVar = "GOATUIN_EDITOR_TEST_KEY"
	t.Setenv(envVar, "new-secret-value")
	env := newEditorEnv(t, editorConfig)

	text, fingerprint := env.loadEditor(t)
	edited := strings.Replace(text, "«secret:0»", `{ env = "`+envVar+`" }`, 1)

	status, body := env.save(t, edited, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Configuration saved and reloaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}
	saved, err := os.ReadFile(env.path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if !strings.Contains(string(saved), `api_key = { env = "`+envVar+`" }`) {
		t.Fatalf("saved config missing the env reference:\n%s", saved)
	}
	env.mu.Lock()
	resolved := env.current.APIKey.Value()
	env.mu.Unlock()
	if resolved != "new-secret-value" {
		t.Fatalf("reloaded APIKey.Value() = %q, want the env value", resolved)
	}
}

// TestConfigEditorLiteralRejected: a placeholder edited to a literal is
// rejected with the exact message and nothing is written.
func TestConfigEditorLiteralRejected(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	mtime, hash := fileState(t, env.path)

	text, fingerprint := env.loadEditor(t)
	edited := strings.Replace(text, "«secret:0»", `"sk-live-new"`, 1)

	status, body := env.save(t, edited, fingerprint)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want the editor page", status)
	}
	if !strings.Contains(body, "secrets must be configured as env or cmd references") {
		t.Fatalf("body missing the exact rejection:\n%s", body)
	}
	assertFileUnchanged(t, env.path, mtime, hash)
	if env.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0", env.reloadCount())
	}
}

// TestConfigEditorHeaderWarning: a literal Authorization header validates and
// saves WITH a warning naming the header.
func TestConfigEditorHeaderWarning(t *testing.T) {
	content := editorConfig + `
[request.headers]
Authorization = "Bearer sk-live-abc"
`
	env := newEditorEnv(t, content)

	text, fingerprint := env.loadEditor(t)
	status, body := env.save(t, text, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Configuration saved and reloaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}
	if !strings.Contains(body, "Warnings") || !strings.Contains(body, "Authorization") {
		t.Fatalf("no warning naming Authorization:\n%s", body)
	}
	warningStart := strings.Index(body, "Warnings")
	warningEnd := strings.Index(body[warningStart:], "</div>")
	if warningEnd < 0 {
		t.Fatalf("unterminated warning block:\n%s", body)
	}
	if section := body[warningStart : warningStart+warningEnd]; strings.Contains(section, "sk-live-abc") {
		t.Fatalf("the warning rendered the literal value:\n%s", section)
	}

	// The heuristic hit joined the shared scrub set on reload.
	env.mu.Lock()
	resolved := env.current
	env.mu.Unlock()
	found := false
	for _, value := range appconfig.HeaderHeuristicValues(resolved) {
		if value == "Bearer sk-live-abc" {
			found = true
		}
	}
	if !found {
		t.Fatal("the warned literal is not in the DEV-4 heuristic set")
	}
}

// TestConfigEditorBenignHeaderNoWarning: X-Title = "goatuin" draws no warning.
func TestConfigEditorBenignHeaderNoWarning(t *testing.T) {
	content := editorConfig + `
[request.headers]
X-Title = "goatuin"
`
	env := newEditorEnv(t, content)

	text, fingerprint := env.loadEditor(t)
	status, body := env.save(t, text, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Configuration saved and reloaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}
	if strings.Contains(body, "Warnings") {
		t.Fatalf("benign header drew a warning:\n%s", body)
	}
}

// TestConfigEditorInvalidTOMLRejected: a syntax error is rejected line-
// referenced and the disk is untouched.
func TestConfigEditorInvalidTOMLRejected(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	mtime, hash := fileState(t, env.path)
	_, fingerprint := env.loadEditor(t)

	status, body := env.save(t, "endpoint = \n", fingerprint)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want the editor page", status)
	}
	if !strings.Contains(body, "line 1") {
		t.Fatalf("the parse error is not line-referenced:\n%s", body)
	}
	assertFileUnchanged(t, env.path, mtime, hash)
	if env.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0", env.reloadCount())
	}
}

// TestConfigEditorSemanticErrorRejected: a bad default_model is rejected line-
// referenced and the disk is untouched.
func TestConfigEditorSemanticErrorRejected(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	mtime, hash := fileState(t, env.path)

	text, fingerprint := env.loadEditor(t)
	edited := strings.Replace(text, `default_model = "canned"`, `default_model = "nope"`, 1)

	status, body := env.save(t, edited, fingerprint)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want the editor page", status)
	}
	if !strings.Contains(body, "line 5") || !strings.Contains(body, `default_model &#34;nope&#34; does not match any [[models]] alias`) {
		t.Fatalf("semantic error not rendered line-referenced:\n%s", body)
	}
	assertFileUnchanged(t, env.path, mtime, hash)
	if env.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0", env.reloadCount())
	}
}

// TestConfigEditorCrashSafety: an injected rename failure leaves the original
// intact and no temp files behind.
func TestConfigEditorCrashSafety(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	mtime, hash := fileState(t, env.path)
	text, fingerprint := env.loadEditor(t)

	renameConfigFile = func(string, string) error { return errors.New("injected rename failure") }
	t.Cleanup(func() { renameConfigFile = os.Rename })

	status, body := env.save(t, text, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Could not write the configuration file") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}
	assertFileUnchanged(t, env.path, mtime, hash)
	if env.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0", env.reloadCount())
	}

	entries, err := os.ReadDir(filepath.Dir(env.path))
	if err != nil {
		t.Fatalf("read config dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(env.path) {
			t.Errorf("leftover file after the failed save: %s", entry.Name())
		}
	}
}

// TestConfigEditorSavedCatalogReachesDashboard: a valid save plus reload swaps
// the snapshot, so the dashboard shows the new model without a restart.
func TestConfigEditorSavedCatalogReachesDashboard(t *testing.T) {
	env := newEditorEnv(t, editorConfig)

	text, fingerprint := env.loadEditor(t)
	edited := text + `
[[models]]
alias = "extra"
model = "extra"
`
	status, body := env.save(t, edited, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "Configuration saved and reloaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}

	response := env.get(t, "/admin/")
	dashboard := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/ = %d, want 200", response.StatusCode)
	}
	if !strings.Contains(dashboard, "extra") {
		t.Fatalf("the dashboard does not reflect the new catalog:\n%s", dashboard)
	}
}

// TestConfigEditorTextCappedAt1MiB: the route keeps the 2 MiB admin cap, but
// the editor text is bounded to 1 MiB (D21/P3-07).
func TestConfigEditorTextCappedAt1MiB(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	mtime, hash := fileState(t, env.path)
	_, fingerprint := env.loadEditor(t)

	status, body := env.save(t, strings.Repeat("x", configEditorMaxBytes+1), fingerprint)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (body:\n%s)", status, body)
	}
	assertFileUnchanged(t, env.path, mtime, hash)
}

// TestConfigEditorStaleFormRejected: the fingerprint catches a file changed
// since the form was rendered, so stale placeholders are never restored.
func TestConfigEditorStaleFormRejected(t *testing.T) {
	env := newEditorEnv(t, editorConfig)
	text, fingerprint := env.loadEditor(t)

	changed := strings.Replace(editorConfig, `unknown_section_note = "preserved"`, `unknown_section_note = "changed on disk"`, 1)
	if err := os.WriteFile(env.path, []byte(changed), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	status, body := env.save(t, text, fingerprint)
	if status != http.StatusOK || !strings.Contains(body, "changed since this form was loaded") {
		t.Fatalf("save = %d, body:\n%s", status, body)
	}
	saved, err := os.ReadFile(env.path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(saved) != changed {
		t.Fatalf("a stale form overwrote the file:\n%s", saved)
	}
}
