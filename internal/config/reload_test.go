package config

// Tests for the shared reload path (P3-08/3.8/D22). internal/config owns the
// decision logic; the SIGHUP wiring and swap are tested in cmd/goatuin and
// internal/httpapi.

import (
	"reflect"
	"testing"
)

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// TestReloadRefusesRestartOnlyAndAppliesLiveKeys is the P3-08 acceptance shape:
// a port change alongside a live change (a new model, the concise flag) keeps
// the old port, applies everything else, and exposes the pending key.
func TestReloadRefusesRestartOnlyAndAppliesLiveKeys(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	path := writeConfig(t, `port = 9090
endpoint = "http://127.0.0.1:11434/v1"
prompt_fn = "concise"

[[models]]
alias = "canned"
model = "canned"

[[models]]
alias = "extra"
model = "extra"
`)

	result, err := Reload(path, base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}

	if result.Config.Port != base.Port {
		t.Errorf("Port = %d, want the running %d (restart-only value must be refused)", result.Config.Port, base.Port)
	}
	if !reflect.DeepEqual(result.Config.RestartOnlyChanged, []string{"port"}) {
		t.Errorf("RestartOnlyChanged = %v, want [port] (the dashboard's pending list)", result.Config.RestartOnlyChanged)
	}
	if !reflect.DeepEqual(result.Summary.PendingRestartOnly, []string{"port"}) {
		t.Errorf("PendingRestartOnly = %v, want [port]", result.Summary.PendingRestartOnly)
	}
	if result.Config.PromptFn != PromptFnConcise {
		t.Errorf("PromptFn = %q, want the live value applied", result.Config.PromptFn)
	}
	if _, ok := result.Config.LookupModel("extra"); !ok {
		t.Error("new model was not applied")
	}
	if !reflect.DeepEqual(result.Summary.ModelsAdded, []string{"extra"}) {
		t.Errorf("ModelsAdded = %v, want [extra]", result.Summary.ModelsAdded)
	}
	if !reflect.DeepEqual(result.Summary.ModelsRemoved, []string{"missing"}) {
		t.Errorf("ModelsRemoved = %v, want [missing]", result.Summary.ModelsRemoved)
	}
	if !contains(result.Summary.LiveChanges, "prompt_fn") {
		t.Errorf("LiveChanges = %v, want prompt_fn", result.Summary.LiveChanges)
	}
	if contains(result.Summary.LiveChanges, "port") {
		t.Errorf("LiveChanges = %v, must not report the refused restart-only key", result.Summary.LiveChanges)
	}
}

// TestRestartOnlyWarningText pins the exact operator warning (3.8/D22).
func TestRestartOnlyWarningText(t *testing.T) {
	want := `restart-only key "port" changed but was not applied; restart required`
	if got := RestartOnlyWarning("port"); got != want {
		t.Fatalf("RestartOnlyWarning(port) = %q, want %q", got, want)
	}
}

// TestReloadRefusesEveryRestartOnlyKey covers the full D22 set: each changed
// value is reverted to the running one and reported, one warning text each.
func TestReloadRefusesEveryRestartOnlyKey(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	path := writeConfig(t, `port = 9090
db_path = "/tmp/goatuin.db"
endpoint = "http://127.0.0.1:11434/v1"

[admin]
enabled = false
prefix = "/ops"

`+basicModels)

	result, err := Reload(path, base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}

	if result.Config.Port != base.Port || result.Config.DBPath != base.DBPath {
		t.Errorf("port/db_path = %d/%q, want the running %d/%q", result.Config.Port, result.Config.DBPath, base.Port, base.DBPath)
	}
	if result.Config.Admin.Enabled != base.Admin.Enabled || result.Config.Admin.Prefix != base.Admin.Prefix {
		t.Errorf("admin = %+v, want the running %+v", result.Config.Admin, base.Admin)
	}
	want := []string{"port", "db_path", "admin.enabled", "admin.prefix"}
	if !reflect.DeepEqual(result.Summary.PendingRestartOnly, want) {
		t.Fatalf("PendingRestartOnly = %v, want %v", result.Summary.PendingRestartOnly, want)
	}
	for _, key := range want {
		if RestartOnlyWarning(key) == "" {
			t.Errorf("empty warning for %q", key)
		}
	}
}

// TestReloadInvalidConfigReturnsError is the SIGHUP failure contract: no result,
// the exact validation message, and nothing for the caller to swap.
func TestReloadInvalidConfigReturnsError(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	path := writeConfig(t, minimalConfig(`default_model = "nope"`))

	result, err := Reload(path, base)
	if err == nil {
		t.Fatal("Reload() error = nil, want validation failure")
	}
	if result != nil {
		t.Fatalf("Reload() result = %+v, want nil on failure", result)
	}
	const want = `default_model "nope" does not match any [[models]] alias`
	if got := err.Error(); got != want {
		t.Fatalf("Reload() error = %q, want %q", got, want)
	}
}

// TestReloadPicksUpRotatedSecret proves an env secret set after boot resolves
// again on reload and is reported as a live change.
func TestReloadPicksUpRotatedSecret(t *testing.T) {
	const envVar = "GOATUIN_TEST_RELOAD_SECRET"
	t.Setenv(envVar, "first-value")

	base := mustLoad(t, minimalConfig(`api_key = { env = "`+envVar+`" }`))
	t.Setenv(envVar, "second-value")

	path := writeConfig(t, minimalConfig(`api_key = { env = "`+envVar+`" }`))
	result, err := Reload(path, base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if got := result.Config.APIKey.Value(); got != "second-value" {
		t.Fatalf("APIKey.Value() = %q, want the reloaded env value", got)
	}
	if !contains(result.Summary.LiveChanges, "api_key") {
		t.Fatalf("LiveChanges = %v, want api_key", result.Summary.LiveChanges)
	}
}

// TestReloadModelChangedKeepsAlias reports an in-place model edit as a live
// change without inventing an add/remove pair.
func TestReloadModelChangedKeepsAlias(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	path := writeConfig(t, `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned-v2"

[[models]]
alias = "missing"
model = "missing"
`)

	result, err := Reload(path, base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if len(result.Summary.ModelsAdded) != 0 || len(result.Summary.ModelsRemoved) != 0 {
		t.Fatalf("added/removed = %v/%v, want none", result.Summary.ModelsAdded, result.Summary.ModelsRemoved)
	}
	if !contains(result.Summary.LiveChanges, "models.canned") {
		t.Fatalf("LiveChanges = %v, want models.canned", result.Summary.LiveChanges)
	}
}

// TestReloadNoChangesHasEmptySummary keeps an unchanged file quiet.
func TestReloadNoChangesHasEmptySummary(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	result, err := Reload(writeConfig(t, minimalConfig("")), base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	summary := result.Summary
	if len(summary.ModelsAdded)+len(summary.ModelsRemoved)+len(summary.LiveChanges)+len(summary.PendingRestartOnly) != 0 {
		t.Fatalf("summary = %+v, want empty", summary)
	}
	if result.Config.RestartOnlyChanged != nil {
		t.Fatalf("RestartOnlyChanged = %v, want nil", result.Config.RestartOnlyChanged)
	}
}

// TestReloadWithoutBase is the defensive first-load shape: every model is new
// and nothing is refused.
func TestReloadWithoutBase(t *testing.T) {
	result, err := Reload(writeConfig(t, minimalConfig("port = 9090")), nil)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if result.Config.Port != 9090 {
		t.Errorf("Port = %d, want 9090 (nothing to refuse against)", result.Config.Port)
	}
	if !reflect.DeepEqual(result.Summary.ModelsAdded, []string{"canned", "missing"}) {
		t.Errorf("ModelsAdded = %v", result.Summary.ModelsAdded)
	}
	if len(result.Summary.PendingRestartOnly) != 0 {
		t.Errorf("PendingRestartOnly = %v, want empty", result.Summary.PendingRestartOnly)
	}
}

// TestReloadEquivalentAdminPrefixIsNotRestartOnly: the mount normalizes the
// prefix, so a trailing-slash rewrite ("/admin/" -> "/admin") changes nothing
// and must not light the restart indicator (L6).
func TestReloadEquivalentAdminPrefixIsNotRestartOnly(t *testing.T) {
	base := mustLoad(t, minimalConfig("[admin]\nprefix = \"/admin\""))
	result, err := Reload(writeConfig(t, minimalConfig("[admin]\nprefix = \"/admin/\"")), base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if len(result.Summary.PendingRestartOnly) != 0 {
		t.Fatalf("PendingRestartOnly = %v, want none for an equivalent prefix", result.Summary.PendingRestartOnly)
	}

	// A real prefix change is still refused and reported.
	result, err = Reload(writeConfig(t, minimalConfig("[admin]\nprefix = \"/ops\"")), base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if result.Config.Admin.Prefix != "/admin" {
		t.Fatalf("Admin.Prefix = %q, want the running /admin", result.Config.Admin.Prefix)
	}
	if !reflect.DeepEqual(result.Summary.PendingRestartOnly, []string{"admin.prefix"}) {
		t.Fatalf("PendingRestartOnly = %v, want [admin.prefix]", result.Summary.PendingRestartOnly)
	}
}

// TestReloadLogFormatIsPendingRestart: the handler encoding is fixed at boot,
// so a format change is kept at the running value, surfaced as pending, and
// never reported as a live change; the level half still applies (M4).
func TestReloadLogFormatIsPendingRestart(t *testing.T) {
	base := mustLoad(t, minimalConfig("[log]\nformat = \"json\"\nlevel = \"info\""))
	result, err := Reload(writeConfig(t, minimalConfig("[log]\nformat = \"text\"\nlevel = \"debug\"")), base)
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if result.Config.Log.Format != "json" {
		t.Fatalf("Log.Format = %q, want the running json", result.Config.Log.Format)
	}
	if result.Config.Log.Level != "debug" {
		t.Fatalf("Log.Level = %q, want the live debug", result.Config.Log.Level)
	}
	if contains(result.Summary.LiveChanges, "log") || contains(result.Summary.LiveChanges, "log.format") {
		t.Errorf("LiveChanges = %v, must not report the refused format", result.Summary.LiveChanges)
	}
	if !contains(result.Summary.LiveChanges, "log.level") {
		t.Errorf("LiveChanges = %v, want log.level", result.Summary.LiveChanges)
	}
	if !reflect.DeepEqual(result.Summary.PendingRestartOnly, []string{"log.format"}) {
		t.Fatalf("PendingRestartOnly = %v, want [log.format] (the dashboard indicator)", result.Summary.PendingRestartOnly)
	}
}
