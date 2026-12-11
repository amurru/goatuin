package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func loadString(t *testing.T, content string) (*Config, error) {
	t.Helper()
	return Load(writeConfig(t, content))
}

func mustLoad(t *testing.T, content string) *Config {
	t.Helper()
	config, err := loadString(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return config
}

func assertError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Load() error = nil, want %q", want)
	}
	if got := err.Error(); got != want {
		t.Fatalf("Load() error = %q, want %q", got, want)
	}
}

const basicModels = `
[[models]]
alias = "canned"
model = "canned"

[[models]]
alias = "missing"
model = "missing"
`

func minimalConfig(extra string) string {
	return "endpoint = \"http://127.0.0.1:11434/v1\"\n" + extra + "\n" + basicModels
}

// TestLoadsUpstreamExampleShape mirrors the upstream server/config.example.toml
// layout: endpoint, default_model, request.body stream_options, two models, and
// a commented [web_tools] table that must stay a comment.
func TestLoadsUpstreamExampleShape(t *testing.T) {
	content := `port = 8080
endpoint = "http://127.0.0.1:11434/v1"
default_model = "canned"

[request.body]
stream_options = { include_usage = true }

[[models]]
alias = "canned"
name = "Canned Model"
description = "The fake upstream"
model = "canned"

[[models]]
alias = "missing"
name = "Missing Model"
description = "The upstream 404s this one"
model = "missing"

# [web_tools]
# brave_api_key = "unused"
# firecrawl_api_key = "unused"
`
	config := mustLoad(t, content)

	if config.Port != 8080 {
		t.Errorf("Port = %d, want 8080", config.Port)
	}
	if config.Endpoint != "http://127.0.0.1:11434/v1" {
		t.Errorf("Endpoint = %q", config.Endpoint)
	}
	if config.DefaultModel != "canned" {
		t.Errorf("DefaultModel = %q, want canned", config.DefaultModel)
	}
	if len(config.Models) != 2 {
		t.Fatalf("len(Models) = %d, want 2", len(config.Models))
	}
	if config.Models[0].Name != "Canned Model" || config.Models[0].Description != "The fake upstream" {
		t.Errorf("first model = %+v", config.Models[0])
	}
	if config.WebTools.Enabled() {
		t.Error("commented [web_tools] must not enable web tools")
	}
	if len(config.Request.Body) != 1 || config.Request.Body[0].Name != "stream_options" {
		t.Errorf("Request.Body = %+v", config.Request.Body)
	}
}

func TestExampleFileLoads(t *testing.T) {
	config, err := Load(filepath.Join("example", "config.example.toml"))
	if err != nil {
		t.Fatalf("Load(example) error = %v", err)
	}
	if len(config.Models) == 0 {
		t.Fatal("example config has no models")
	}
}

func TestMissingEndpoint(t *testing.T) {
	_, err := loadString(t, basicModels)
	assertError(t, err, `Config is missing required key "endpoint"`)

	_, err = loadString(t, `endpoint = ""
`+basicModels)
	assertError(t, err, `Config is missing required key "endpoint"`)
}

func TestEndpointWrongType(t *testing.T) {
	_, err := loadString(t, "endpoint = 42\n"+basicModels)
	assertError(t, err, "Config endpoint must be a string")
}

func TestEmptyModels(t *testing.T) {
	_, err := loadString(t, `endpoint = "http://127.0.0.1:11434/v1"`)
	assertError(t, err, "Config needs at least one [[models]] entry")

	_, err = loadString(t, `endpoint = "http://127.0.0.1:11434/v1"
models = []
`)
	assertError(t, err, "Config needs at least one [[models]] entry")
}

func TestModelRequiredKeys(t *testing.T) {
	_, err := loadString(t, `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
model = "m"
`)
	assertError(t, err, `Config [[models]] entry is missing required key "alias"`)

	_, err = loadString(t, `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "a"
`)
	assertError(t, err, `Config [[models]] entry "a" is missing required key "model"`)
}

func TestAliasUniqueness(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "same"
model = "one"

[[models]]
alias = "same"
model = "two"
`
	_, err := loadString(t, content)
	assertError(t, err, `Config [[models]] alias "same" is duplicated`)
}

func TestBadDefaultModel(t *testing.T) {
	_, err := loadString(t, minimalConfig(`default_model = "nope"`))
	assertError(t, err, `default_model "nope" does not match any [[models]] alias`)
}

func TestDefaultModelDefaultsToFirst(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	if config.DefaultModel != "canned" {
		t.Fatalf("DefaultModel = %q, want first alias", config.DefaultModel)
	}
}

func TestModelDefaults(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	model := config.Models[0]
	if model.Name != "canned" {
		t.Errorf("Name = %q, want alias default", model.Name)
	}
	if model.Description != "" {
		t.Errorf("Description = %q, want empty default", model.Description)
	}
	if model.Protocol != ProtocolChatCompletions {
		t.Errorf("Protocol = %q, want chat_completions", model.Protocol)
	}
	if model.TimeoutSeconds != 300 {
		t.Errorf("TimeoutSeconds = %d, want 300", model.TimeoutSeconds)
	}
	if model.Retries != 2 {
		t.Errorf("Retries = %d, want 2", model.Retries)
	}
	if model.Endpoint != config.Endpoint {
		t.Errorf("Endpoint = %q, want global endpoint", model.Endpoint)
	}
}

func TestEmptyInlineAPIKey(t *testing.T) {
	_, err := loadString(t, minimalConfig(`api_key = ""`))
	assertError(t, err, "Config api_key must not be empty")
}

func TestAPIKeyEnvForm(t *testing.T) {
	t.Setenv("GOATUIN_TEST_API_KEY", "sk-env-value")
	config := mustLoad(t, minimalConfig(`api_key = { env = "GOATUIN_TEST_API_KEY" }`))
	if config.APIKey.Value() != "sk-env-value" {
		t.Fatalf("APIKey.Value() = %q", config.APIKey.Value())
	}
	if config.APIKey.Kind() != SecretEnv {
		t.Fatalf("APIKey.Kind() = %v, want SecretEnv", config.APIKey.Kind())
	}
	if config.Models[0].APIKey.Value() != "sk-env-value" {
		t.Fatalf("model inherited key = %q", config.Models[0].APIKey.Value())
	}
}

func TestAPIKeyEnvUnset(t *testing.T) {
	const name = "GOATUIN_TEST_DEFINITELY_UNSET"
	if err := os.Unsetenv(name); err != nil {
		t.Fatalf("unset: %v", err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(name) })

	_, err := loadString(t, minimalConfig(`api_key = { env = "`+name+`" }`))
	if err == nil {
		t.Fatal("Load() error = nil, want unset env failure")
	}
	want := fmt.Sprintf(`Config api_key references environment variable %q, which is not set`, name)
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestAPIKeyCommandForm(t *testing.T) {
	config := mustLoad(t, minimalConfig(`api_key = { cmd = { run = "printf", args = ["sk-cmd-value"] } }`))
	if config.APIKey.Value() != "sk-cmd-value" {
		t.Fatalf("APIKey.Value() = %q, want trimmed stdout", config.APIKey.Value())
	}
	if config.APIKey.Kind() != SecretCommand {
		t.Fatalf("APIKey.Kind() = %v, want SecretCommand", config.APIKey.Kind())
	}
}

func TestAPIKeyCommandFails(t *testing.T) {
	_, err := loadString(t, minimalConfig(`api_key = { cmd = { run = "false" } }`))
	if err == nil {
		t.Fatal("Load() error = nil, want command failure")
	}
	want := `Config api_key command "false" failed: exit status 1`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestAPIKeyCommandEmptyOutput(t *testing.T) {
	_, err := loadString(t, minimalConfig(`api_key = { cmd = { run = "true" } }`))
	assertError(t, err, `Config api_key command "true" produced empty output`)
}

func TestSecretErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "empty table",
			content: `api_key = {}`,
			want:    `Config api_key must be a non-empty string, { env = "VAR" }, or { cmd = { run = ... } }`,
		},
		{
			name:    "env and cmd",
			content: `api_key = { env = "A", cmd = { run = "true" } }`,
			want:    "Config api_key cannot set both env and cmd",
		},
		{
			name:    "cmd without run",
			content: `api_key = { cmd = {} }`,
			want:    `Config api_key cmd is missing required key "run"`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadString(t, minimalConfig(test.content))
			assertError(t, err, test.want)
		})
	}
}

// TestBootErrorWordingPinned records the deliberate boot-error wording
// divergences from the Elixir reference (config.ex:70-131). docs/CONFIG.md
// pins the Go sentences, so P1-01's "mirror the Elixir wording" is recorded as
// a divergence here rather than silently aligned. The Elixir forms are quoted
// beside each case. The four blueprint-pinned strings (missing endpoint, no
// models, bad default_model, empty inline api_key) are unchanged and tested
// elsewhere.
func TestBootErrorWordingPinned(t *testing.T) {
	const envVar = "GOATUIN_TEST_WORDING_UNSET"
	if err := os.Unsetenv(envVar); err != nil {
		t.Fatalf("unset: %v", err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(envVar) })

	tests := []struct {
		name    string
		content string
		// Elixir (config.ex): the reference wording this Go sentence diverges
		// from.
		want string
	}{
		{
			name:    "unset env var",
			content: `api_key = { env = "` + envVar + `" }`,
			// Elixir: Config names api_key env var VAR, but it is not set
			want: fmt.Sprintf(`Config api_key references environment variable %q, which is not set`, envVar),
		},
		{
			name:    "cmd without run",
			content: `api_key = { cmd = {} }`,
			// Elixir: Config api_key specified `cmd` with no `run` option
			want: `Config api_key cmd is missing required key "run"`,
		},
		{
			name:    "cmd empty output",
			content: `api_key = { cmd = { run = "true" } }`,
			// Elixir: Config api_key cmd produced an empty value
			want: `Config api_key command "true" produced empty output`,
		},
		{
			name:    "cmd non-zero exit",
			content: `api_key = { cmd = { run = "false" } }`,
			// Elixir: Config api_key cmd failed with exit N
			want: `Config api_key command "false" failed: exit status 1`,
		},
		{
			name:    "web tools without a key",
			content: "[web_tools]",
			// Elixir: Config [web_tools] needs brave_api_key and/or firecrawl_api_key
			want: "Config [web_tools] must include brave_api_key, firecrawl_api_key, exa_api_key, tavily_api_key, or searxng_url",
		},
		{
			name:    "secret of the wrong shape",
			content: `api_key = 123`,
			// Elixir: Config api_key must have an `env` or `cmd` key or be a string, got: ...
			want: `Config api_key must be a non-empty string, { env = "VAR" }, or { cmd = { run = ... } }`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadString(t, minimalConfig(test.content))
			assertError(t, err, test.want)
		})
	}
}

func TestAuthTokenSecret(t *testing.T) {
	config := mustLoad(t, minimalConfig(`auth_token = "bearer-secret"`))
	if config.AuthToken.Value() != "bearer-secret" {
		t.Fatalf("AuthToken.Value() = %q", config.AuthToken.Value())
	}
}

func TestWebToolsRequiresAKey(t *testing.T) {
	_, err := loadString(t, minimalConfig("[web_tools]"))
	assertError(t, err, "Config [web_tools] must include brave_api_key, firecrawl_api_key, exa_api_key, tavily_api_key, or searxng_url")
}

func TestWebToolsBraveOnly(t *testing.T) {
	config := mustLoad(t, minimalConfig(`
[web_tools]
brave_api_key = "brave-key"
`))
	if config.WebTools.BraveAPIKey.Value() != "brave-key" {
		t.Errorf("brave key = %q", config.WebTools.BraveAPIKey.Value())
	}
	if config.WebTools.FirecrawlAPIKey.IsSet() {
		t.Error("firecrawl key set unexpectedly")
	}
}

func TestWebToolsFirecrawlOnly(t *testing.T) {
	config := mustLoad(t, minimalConfig(`
[web_tools]
firecrawl_api_key = "firecrawl-key"
`))
	if config.WebTools.FirecrawlAPIKey.Value() != "firecrawl-key" {
		t.Errorf("firecrawl key = %q", config.WebTools.FirecrawlAPIKey.Value())
	}
	if config.WebTools.BraveAPIKey.IsSet() {
		t.Error("brave key set unexpectedly")
	}
}

func TestWebToolsEmptySecret(t *testing.T) {
	_, err := loadString(t, minimalConfig(`
[web_tools]
brave_api_key = ""
firecrawl_api_key = "x"
`))
	assertError(t, err, "Config brave_api_key must not be empty")
}

func TestWebToolsSearchProviderSelection(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    SearchProvider
	}{
		{"auto brave", `[web_tools]
brave_api_key = "k"
`, SearchProviderBrave},
		{"auto exa", `[web_tools]
exa_api_key = "k"
`, SearchProviderExa},
		{"auto tavily", `[web_tools]
tavily_api_key = "k"
`, SearchProviderTavily},
		{"auto searxng", `[web_tools]
searxng_url = "http://127.0.0.1:8888"
`, SearchProviderSearxng},
		{"firecrawl stays scrape-only", `[web_tools]
firecrawl_api_key = "k"
`, ""},
		{"explicit firecrawl", `[web_tools]
web_search_provider = "firecrawl"
firecrawl_api_key = "k"
`, SearchProviderFirecrawl},
		{"explicit wins over auto", `[web_tools]
web_search_provider = "searxng"
brave_api_key = "k"
searxng_url = "http://127.0.0.1:8888"
`, SearchProviderSearxng},
		{"explicit duckduckgo needs no credential", `[web_tools]
web_search_provider = "duckduckgo"
`, SearchProviderDuckDuckGo},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := mustLoad(t, minimalConfig(test.content))
			if got := config.WebTools.EffectiveSearchProvider(); got != test.want {
				t.Errorf("EffectiveSearchProvider() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWebToolsSearchProviderValidation(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "unknown provider",
			content: "[web_tools]\nweb_search_provider = \"banana\"\nbrave_api_key = \"k\"\n",
			want:    `Config web_search_provider must be one of "brave", "firecrawl", "searxng", "exa", "tavily", or "duckduckgo", got "banana"`,
		},
		{
			name:    "provider without its key",
			content: "[web_tools]\nweb_search_provider = \"exa\"\nbrave_api_key = \"k\"\n",
			want:    `Config web_search_provider "exa" requires exa_api_key`,
		},
		{
			name:    "searxng without url",
			content: "[web_tools]\nweb_search_provider = \"searxng\"\nbrave_api_key = \"k\"\n",
			want:    `Config web_search_provider "searxng" requires searxng_url`,
		},
		{
			name:    "searxng url without scheme",
			content: "[web_tools]\nsearxng_url = \"127.0.0.1:8888\"\n",
			want:    "Config searxng_url: invalid endpoint URL: 127.0.0.1:8888",
		},
		{
			name:    "searxng url metadata rejected",
			content: "[web_tools]\nsearxng_url = \"http://169.254.169.254\"\n",
			want:    `Config searxng_url: endpoint URL "http://169.254.169.254" resolves to a link-local or metadata address, which is not allowed`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadString(t, minimalConfig(test.content))
			assertError(t, err, test.want)
		})
	}
}

func TestPerModelOverrides(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "global-key"

[request.body]
global_field = "global"

[[models]]
alias = "inheritor"
model = "model-a"

[[models]]
alias = "responses-model"
model = "model-b"
endpoint = "http://10.0.0.5:9000/v1"
api_key = "model-key"
protocol = "responses"
temperature = 0.2
max_tokens = 8192
timeout_seconds = 120
retries = 0
reasoning = { effort = "high", summary = "auto" }

[models.body]
model_field = "model"
`
	config := mustLoad(t, content)

	inheritor := config.Models[0]
	if inheritor.Endpoint != "http://127.0.0.1:11434/v1" {
		t.Errorf("inheritor endpoint = %q", inheritor.Endpoint)
	}
	if inheritor.APIKey.Value() != "global-key" {
		t.Errorf("inheritor key = %q", inheritor.APIKey.Value())
	}
	if inheritor.Protocol != ProtocolChatCompletions {
		t.Errorf("inheritor protocol = %q", inheritor.Protocol)
	}

	responses := config.Models[1]
	if responses.Endpoint != "http://10.0.0.5:9000/v1" {
		t.Errorf("responses endpoint = %q", responses.Endpoint)
	}
	if responses.APIKey.Value() != "model-key" {
		t.Errorf("responses key = %q", responses.APIKey.Value())
	}
	if responses.Protocol != ProtocolResponses {
		t.Errorf("responses protocol = %q", responses.Protocol)
	}
	if responses.Temperature == nil || *responses.Temperature != 0.2 {
		t.Errorf("responses temperature = %v", responses.Temperature)
	}
	if responses.MaxTokens == nil || *responses.MaxTokens != 8192 {
		t.Errorf("responses max tokens = %v", responses.MaxTokens)
	}
	if responses.Reasoning == nil || responses.Reasoning.Effort != "high" || responses.Reasoning.Summary != "auto" {
		t.Errorf("responses reasoning = %+v", responses.Reasoning)
	}
	if responses.TimeoutSeconds != 120 || responses.Retries != 0 {
		t.Errorf("responses timeout/retries = %d/%d", responses.TimeoutSeconds, responses.Retries)
	}
	// A responses model does not inherit the chat-completions request body.
	for _, field := range responses.Body {
		if field.Name == "global_field" {
			t.Fatalf("responses model inherited global body: %+v", responses.Body)
		}
	}
	if len(responses.Body) != 1 || responses.Body[0].Name != "model_field" {
		t.Errorf("responses body = %+v", responses.Body)
	}
}

func TestPerModelBodyMerge(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[request.body]
shared = "global"
top = "global"

[[models]]
alias = "a"
model = "m"

[models.body]
top = "model"
extra = 1
`
	config := mustLoad(t, content)
	names := make([]string, len(config.Models[0].Body))
	for index, field := range config.Models[0].Body {
		names[index] = field.Name
	}
	if !reflect.DeepEqual(names, []string{"extra", "shared", "top"}) {
		t.Fatalf("body fields = %v", names)
	}
	if config.Models[0].Body[2].Value != "model" {
		t.Fatalf("model body did not override global: %+v", config.Models[0].Body)
	}
}

func TestProtocolValidation(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "bad"
model = "m"
protocol = "banana"
`
	_, err := loadString(t, content)
	assertError(t, err, `Invalid config for model "bad": protocol must be "chat_completions" or "responses", got "banana"`)
}

// TestResponsesReservedBodyFieldsRejectedAtLoad is the M1 load-time gate: a
// protocol="responses" model that overrides an adapter-owned body key must fail
// boot with its alias and the key, not load and be silently dropped at runtime.
func TestResponsesReservedBodyFieldsRejectedAtLoad(t *testing.T) {
	// The full Responses reserved set, kept explicit here so the test is an
	// independent oracle: dropping a key from the adapter's list fails this.
	for _, key := range []string{
		"stream",
		"model",
		"input",
		"instructions",
		"tools",
		"parallel_tool_calls",
		"previous_response_id",
		"store",
	} {
		t.Run(key, func(t *testing.T) {
			content := fmt.Sprintf(`endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "resp"
model = "m"
protocol = "responses"

[models.body]
%s = true
`, key)
			_, err := loadString(t, content)
			assertError(t, err, fmt.Sprintf(
				`Invalid config for model "resp": request body field %q is set by the adapter and cannot be overridden`,
				key,
			))
		})
	}
}

// TestResponsesNonReservedBodyAllowed keeps the chat-completions reserved
// behaviour untouched: a non-reserved field still loads for a responses model.
func TestResponsesNonReservedBodyAllowed(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "resp"
model = "m"
protocol = "responses"

[models.body]
tool_choice = "auto"
`
	config := mustLoad(t, content)
	if len(config.Models[0].Body) != 1 || config.Models[0].Body[0].Name != "tool_choice" {
		t.Fatalf("body = %+v, want tool_choice", config.Models[0].Body)
	}
}

func TestSchemaVersionTooNew(t *testing.T) {
	_, err := loadString(t, minimalConfig("schema_version = 2"))
	assertError(t, err, "config schema version 2 is newer than this binary supports (1); upgrade goatuin")
}

func TestSchemaVersionDefaultAndExplicit(t *testing.T) {
	if got := mustLoad(t, minimalConfig("")).SchemaVersion; got != 1 {
		t.Errorf("default SchemaVersion = %d", got)
	}
	if got := mustLoad(t, minimalConfig("schema_version = 1")).SchemaVersion; got != 1 {
		t.Errorf("explicit SchemaVersion = %d", got)
	}
}

func TestPromptFnValidation(t *testing.T) {
	_, err := loadString(t, minimalConfig(`prompt_fn = "banana"`))
	assertError(t, err, `Config prompt_fn must be "default" or "concise", got "banana"`)
}

func TestPromptFnDefaultOff(t *testing.T) {
	if got := mustLoad(t, minimalConfig("")).PromptFn; got != PromptFnDefault {
		t.Errorf("PromptFn = %q, want default", got)
	}
	if got := mustLoad(t, minimalConfig(`prompt_fn = "default"`)).PromptFn; got != PromptFnDefault {
		t.Errorf("PromptFn = %q, want default", got)
	}
}

func TestPromptFnConcise(t *testing.T) {
	if got := mustLoad(t, minimalConfig(`prompt_fn = "concise"`)).PromptFn; got != PromptFnConcise {
		t.Errorf("PromptFn = %q, want concise", got)
	}
}

func TestPromptSettingsDefaults(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	if config.DevMode {
		t.Errorf("DevMode = true, want false")
	}
	if config.SafetyPrompt != "" {
		t.Errorf("SafetyPrompt = %q, want empty", config.SafetyPrompt)
	}
	if config.ExtraGuidance != nil {
		t.Errorf("ExtraGuidance = %q, want nil", *config.ExtraGuidance)
	}
}

func TestPromptSettingsParsed(t *testing.T) {
	config := mustLoad(t, minimalConfig(`
dev_mode = true
safety_prompt = "Always prefer read-only commands."
extra_guidance = "Prefer fish-compatible commands."
`))
	if !config.DevMode {
		t.Error("DevMode = false, want true")
	}
	if config.SafetyPrompt != "Always prefer read-only commands." {
		t.Errorf("SafetyPrompt = %q", config.SafetyPrompt)
	}
	if config.ExtraGuidance == nil || *config.ExtraGuidance != "Prefer fish-compatible commands." {
		t.Errorf("ExtraGuidance = %v", config.ExtraGuidance)
	}
}

func TestExtraGuidanceEmptyIsNil(t *testing.T) {
	if got := mustLoad(t, minimalConfig(`extra_guidance = ""`)).ExtraGuidance; got != nil {
		t.Errorf("ExtraGuidance = %q, want nil for an empty value", *got)
	}
}

func TestPromptSettingsValidation(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "dev_mode wrong type",
			content: `dev_mode = "yes"`,
			want:    "Config dev_mode must be a boolean",
		},
		{
			name:    "safety_prompt wrong type",
			content: `safety_prompt = 1`,
			want:    "Config safety_prompt must be a string",
		},
		{
			name:    "extra_guidance wrong type",
			content: `extra_guidance = ["x"]`,
			want:    "Config extra_guidance must be a string",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadString(t, minimalConfig(test.content))
			assertError(t, err, test.want)
		})
	}
}

func TestRestartOnlyClassification(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	next := mustLoad(t, `port = 9090
endpoint = "http://127.0.0.1:11434/v1"
db_path = "/tmp/goatuin.db"

[admin]
enabled = false
prefix = "/ops"

[[models]]
alias = "canned"
model = "canned"

[[models]]
alias = "missing"
model = "missing"
`)
	want := []string{"port", "db_path", "admin.enabled", "admin.prefix"}
	if got := next.RestartOnlyChanges(base); !reflect.DeepEqual(got, want) {
		t.Fatalf("RestartOnlyChanges() = %v, want %v", got, want)
	}
}

func TestRestartOnlyNoChanges(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	next := mustLoad(t, minimalConfig(""))
	if got := next.RestartOnlyChanges(base); got != nil {
		t.Fatalf("RestartOnlyChanges() = %v, want nil", got)
	}
	if base.RestartOnlyChanges(nil) != nil {
		t.Fatal("restart-only comparison against nil base must be nil")
	}
}

func TestLoadWithBaseMarksRestartOnly(t *testing.T) {
	base := mustLoad(t, minimalConfig(""))
	path := writeConfig(t, `port = 9090
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
`)
	next, err := LoadWithBase(path, base)
	if err != nil {
		t.Fatalf("LoadWithBase() error = %v", err)
	}
	if !reflect.DeepEqual(next.RestartOnlyChanged, []string{"port"}) {
		t.Fatalf("RestartOnlyChanged = %v, want [port]", next.RestartOnlyChanged)
	}
}

func TestDEV2MetadataRejected(t *testing.T) {
	for _, endpoint := range []string{
		"http://169.254.169.254/v1",
		"http://[fe80::1]/v1",
	} {
		content := fmt.Sprintf(`endpoint = %q

[[models]]
alias = "metadata"
model = "m"
`, endpoint)
		_, err := loadString(t, content)
		if err == nil {
			t.Fatalf("Load(%q) error = nil, want DEV-2 rejection", endpoint)
		}
		want := fmt.Sprintf(
			`Invalid config for model "metadata": endpoint URL %q resolves to a link-local or metadata address, which is not allowed`,
			endpoint,
		)
		if err.Error() != want {
			t.Fatalf("Load(%q) error = %q, want %q", endpoint, err.Error(), want)
		}
	}
}

func TestDEV2LoopbackAccepted(t *testing.T) {
	for _, endpoint := range []string{
		"http://127.0.0.1:11434/v1",
		"http://[::1]:9000/v1",
	} {
		content := fmt.Sprintf(`endpoint = %q

[[models]]
alias = "local"
model = "m"
`, endpoint)
		if _, err := loadString(t, content); err != nil {
			t.Fatalf("Load(%q) error = %v, want accepted", endpoint, err)
		}
	}
}

func TestDEV2RFC1918Accepted(t *testing.T) {
	for _, endpoint := range []string{
		"http://10.1.2.3/v1",
		"http://192.168.1.9/v1",
	} {
		content := fmt.Sprintf(`endpoint = %q

[[models]]
alias = "private"
model = "m"
`, endpoint)
		if _, err := loadString(t, content); err != nil {
			t.Fatalf("Load(%q) error = %v, want accepted", endpoint, err)
		}
	}
}

func TestUnknownKeysIgnored(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
future_key = "ignored"

[future_section]
value = 1

[request.body]
known = true

[[models]]
alias = "a"
model = "m"
model_future_key = 42

[models.body]
also_known = "yes"
`
	config := mustLoad(t, content)
	if len(config.Models) != 1 {
		t.Fatalf("len(Models) = %d", len(config.Models))
	}
}

func TestRequestHeadersSortedAndExpanded(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[request.headers]
X-Zebra = "z"
Authorization = "Bearer {{api_key}}"
X-Alpha = "a"

[[models]]
alias = "a"
model = "m"
`
	config := mustLoad(t, content)
	want := []string{"Authorization", "X-Alpha", "X-Zebra"}
	got := make([]string, len(config.Request.Headers))
	for index, header := range config.Request.Headers {
		got[index] = header.Name
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("header names = %v, want %v", got, want)
	}

	var authorization string
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "authorization") {
			authorization = header.Value
		}
	}
	if authorization != "Bearer sk-key" {
		t.Fatalf("expanded authorization = %q", authorization)
	}
}

func TestPlaceholderWithoutKey(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[request.headers]
Authorization = "Bearer {{api_key}}"

[[models]]
alias = "a"
model = "m"
`
	_, err := loadString(t, content)
	if err == nil || !strings.Contains(err.Error(), `header value "Bearer {{api_key}}" references {{api_key}} but no API key is configured`) {
		t.Fatalf("error = %v, want placeholder-without-key failure", err)
	}
}

func TestRequestHeadersReplaceDefault(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[request.headers]
X-Custom = "value"

[[models]]
alias = "a"
model = "m"
`
	config := mustLoad(t, content)
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "authorization") {
			t.Fatalf("explicit headers must replace the default authorization: %+v", config.Models[0].Options.Headers)
		}
	}
}

func TestPerModelExtraHeadersEmptyKeepsDefault(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[[models]]
alias = "a"
model = "m"

[models.extra_headers]
`
	config := mustLoad(t, content)
	var foundAuth bool
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "authorization") && header.Value == "Bearer sk-key" {
			foundAuth = true
		}
	}
	if !foundAuth {
		t.Fatalf("empty extra_headers table suppressed the default auth: %+v", config.Models[0].Options.Headers)
	}
}

func TestPerModelEmptyHeadersReplaceDefault(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[[models]]
alias = "a"
model = "m"

[models.headers]
`
	config := mustLoad(t, content)
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "authorization") {
			t.Fatalf("explicit empty headers must replace the default: %+v", config.Models[0].Options.Headers)
		}
	}
}

func TestPerModelExtraHeadersAddToDefaults(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[[models]]
alias = "a"
model = "m"

[models.extra_headers]
X-Trace = "trace"
`
	config := mustLoad(t, content)
	var foundAuth, foundTrace bool
	for _, header := range config.Models[0].Options.Headers {
		switch {
		case strings.EqualFold(header.Name, "authorization"):
			foundAuth = header.Value == "Bearer sk-key"
		case header.Name == "X-Trace":
			foundTrace = header.Value == "trace"
		}
	}
	if !foundAuth || !foundTrace {
		t.Fatalf("headers = %+v, want default auth plus extra header", config.Models[0].Options.Headers)
	}
}

// TestPerModelExtraHeadersDeduplicateCaseInsensitively pins M3: a header
// present in both the effective table and extra_headers collapses to one entry
// (case-insensitively) and the extra value wins, matching mergeBody.
func TestPerModelExtraHeadersDeduplicateCaseInsensitively(t *testing.T) {
	tests := []struct {
		name      string
		baseName  string
		extraName string
	}{
		{name: "same spelling", baseName: "Authorization", extraName: "Authorization"},
		{name: "different case", baseName: "Authorization", extraName: "authorization"},
		{name: "different capitalization", baseName: "authorization", extraName: "AUTHORIZATION"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := fmt.Sprintf(`endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[request.headers]
%s = "Bearer base"

[[models]]
alias = "a"
model = "m"

[models.extra_headers]
%s = "Bearer extra"
`, test.baseName, test.extraName)
			config := mustLoad(t, content)

			var values []string
			for _, header := range config.Models[0].Options.Headers {
				if strings.EqualFold(header.Name, "authorization") {
					values = append(values, header.Value)
				}
			}
			if len(values) != 1 || values[0] != "Bearer extra" {
				t.Fatalf("authorization headers = %v, want exactly one extra value", values)
			}
		})
	}
}

// TestExtraHeaderAuthorizationSuppressesDefaultAuth pins the second half of M3:
// when extra_headers already carries an Authorization header (any case
// spelling), the adapter's default Bearer {{api_key}} is not injected, so the
// operator header is the only auth line sent and the resolved key never leaks.
func TestExtraHeaderAuthorizationSuppressesDefaultAuth(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-key"

[[models]]
alias = "a"
model = "m"

[models.extra_headers]
authorization = "Bearer extra"
`
	config := mustLoad(t, content)

	var values []string
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "authorization") {
			values = append(values, header.Value)
		}
	}
	if len(values) != 1 || values[0] != "Bearer extra" {
		t.Fatalf("authorization headers = %v, want exactly the extra header", values)
	}
	for _, value := range values {
		if strings.Contains(value, "sk-key") {
			t.Fatalf("authorization headers = %v, default key leaked", values)
		}
	}
}

// TestExtraHeadersDeduplicateNonAuthHeader pins that deduplication is not
// auth-specific: any header name present in both tables collapses, extra wins.
func TestExtraHeadersDeduplicateNonAuthHeader(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"

[request.headers]
X-Trace = "base"

[[models]]
alias = "a"
model = "m"

[models.extra_headers]
x-trace = "extra"
`
	config := mustLoad(t, content)

	var values []string
	for _, header := range config.Models[0].Options.Headers {
		if strings.EqualFold(header.Name, "x-trace") {
			values = append(values, header.Value)
		}
	}
	if len(values) != 1 || values[0] != "extra" {
		t.Fatalf("x-trace headers = %v, want exactly the extra value", values)
	}
}

func TestSecretRedaction(t *testing.T) {
	config := mustLoad(t, minimalConfig(`api_key = "sk-live-super-secret"`))

	for _, format := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
		got := fmt.Sprintf(format, config.APIKey)
		if strings.Contains(got, "sk-live-super-secret") {
			t.Errorf("fmt %q leaked secret: %s", format, got)
		}
	}
	if got := fmt.Sprintf("%v", *config); strings.Contains(got, "sk-live-super-secret") {
		t.Errorf("config formatting leaked secret: %s", got)
	}
	if !strings.Contains(config.APIKey.String(), "set (inline)") {
		t.Errorf("Secret.String() = %q", config.APIKey.String())
	}
	if config.APIKey.Value() != "sk-live-super-secret" {
		t.Errorf("Value() = %q", config.APIKey.Value())
	}
}

// TestModelFormattingRedactsResolvedSecrets pins L10: formatting a resolved
// Model (or its Options) must not print the expanded Authorization header,
// because Model.Options.Headers carry the resolved key for the default auth
// template.
func TestModelFormattingRedactsResolvedSecrets(t *testing.T) {
	config := mustLoad(t, minimalConfig(`api_key = "sk-live-super-secret"`))
	model := config.Models[0]

	for _, format := range []string{"%v", "%s", "%+v", "%#v"} {
		got := fmt.Sprintf(format, model)
		if strings.Contains(got, "sk-live-super-secret") {
			t.Errorf("model format %q leaked the key: %s", format, got)
		}
		got = fmt.Sprintf(format, model.Options)
		if strings.Contains(got, "sk-live-super-secret") {
			t.Errorf("options format %q leaked the key: %s", format, got)
		}
	}

	// The options header really does carry the expanded key; the redaction is
	// in formatting, not in the model.
	var found bool
	for _, header := range model.Options.Headers {
		if strings.EqualFold(header.Name, "authorization") && header.Value == "Bearer sk-live-super-secret" {
			found = true
		}
	}
	if !found {
		t.Fatalf("test setup: expanded authorization header missing from %+v", model.Options.Headers)
	}
}

func TestUnsetSecretFormatting(t *testing.T) {
	var secret Secret
	if got := fmt.Sprintf("%v", secret); got != "unset" {
		t.Fatalf("zero Secret formats as %q, want unset", got)
	}
	if secret.IsSet() {
		t.Fatal("zero Secret reports set")
	}
	if secret.Source() != "" {
		t.Fatalf("zero Secret.Source() = %q", secret.Source())
	}
}

func TestPortValidation(t *testing.T) {
	_, err := loadString(t, minimalConfig("port = 70000"))
	assertError(t, err, "Config port must be between 1 and 65535")
}

func TestKeepaliveAndBodyLimit(t *testing.T) {
	config := mustLoad(t, minimalConfig(`keepalive_seconds = 20
request_body_limit_mb = 32
`))
	if config.KeepaliveSeconds != 20 {
		t.Errorf("KeepaliveSeconds = %d", config.KeepaliveSeconds)
	}
	if config.RequestBodyLimitMB != 32 {
		t.Errorf("RequestBodyLimitMB = %d", config.RequestBodyLimitMB)
	}

	_, err := loadString(t, minimalConfig("keepalive_seconds = 0"))
	assertError(t, err, "Config keepalive_seconds must be greater than 0")

	_, err = loadString(t, minimalConfig("request_body_limit_mb = 0"))
	assertError(t, err, "Config request_body_limit_mb must be greater than 0")
}

func TestAdminDefaultsAndValidation(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	if !config.Admin.Enabled || config.Admin.Prefix != "/admin" || config.Admin.SessionTTLHours != 168 {
		t.Fatalf("admin defaults = %+v", config.Admin)
	}

	config = mustLoad(t, minimalConfig(`
[admin]
enabled = false
prefix = "/ops"
session_ttl_hours = 24
`))
	if config.Admin.Enabled || config.Admin.Prefix != "/ops" || config.Admin.SessionTTLHours != 24 {
		t.Fatalf("admin = %+v", config.Admin)
	}

	_, err := loadString(t, minimalConfig(`
[admin]
prefix = "ops"
`))
	assertError(t, err, `Config admin.prefix must start with "/"`)
}

func TestInspectorAndLogValidation(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	if config.Inspector.Content != "full" || config.Inspector.MaxPayloadBytes != 4096 {
		t.Fatalf("inspector defaults = %+v", config.Inspector)
	}
	if config.Log.Level != "info" || config.Log.Format != "json" {
		t.Fatalf("log defaults = %+v", config.Log)
	}

	config = mustLoad(t, minimalConfig(`
[inspector]
content = "off"
max_payload_bytes = 1024

[log]
level = "debug"
format = "text"
`))
	if config.Inspector.Content != "off" || config.Inspector.MaxPayloadBytes != 1024 {
		t.Fatalf("inspector = %+v", config.Inspector)
	}
	if config.Log.Level != "debug" || config.Log.Format != "text" {
		t.Fatalf("log = %+v", config.Log)
	}

	_, err := loadString(t, minimalConfig("[inspector]\ncontent = \"banana\"\n"))
	if err == nil || !strings.Contains(err.Error(), "inspector.content") {
		t.Fatalf("error = %v, want inspector.content failure", err)
	}
	_, err = loadString(t, minimalConfig("[log]\nlevel = \"banana\"\n"))
	if err == nil || !strings.Contains(err.Error(), "log.level") {
		t.Fatalf("error = %v, want log.level failure", err)
	}
}

func TestDBPath(t *testing.T) {
	if got := mustLoad(t, minimalConfig("")).DBPath; got != "" {
		t.Errorf("default DBPath = %q, want empty", got)
	}
	if got := mustLoad(t, minimalConfig(`db_path = "/data/goatuin.db"`)).DBPath; got != "/data/goatuin.db" {
		t.Errorf("DBPath = %q", got)
	}
}

func TestCatalog(t *testing.T) {
	config := mustLoad(t, minimalConfig(""))
	catalog := config.Catalog()
	if catalog.DefaultAlias != "canned" {
		t.Errorf("DefaultAlias = %q", catalog.DefaultAlias)
	}
	if len(catalog.Models) != 2 {
		t.Fatalf("len(Models) = %d", len(catalog.Models))
	}
	for _, entry := range catalog.Models {
		if !entry.VisibleInCLI {
			t.Errorf("model %q not visible", entry.Alias)
		}
	}
	if _, ok := config.LookupModel("missing"); !ok {
		t.Error("LookupModel(missing) not found")
	}
}

func TestLoadBytes(t *testing.T) {
	config, err := LoadBytes([]byte(minimalConfig("")))
	if err != nil {
		t.Fatalf("LoadBytes() error = %v", err)
	}
	if config.SourcePath != "" {
		t.Errorf("SourcePath = %q, want empty", config.SourcePath)
	}
	if config.LoadedAt.IsZero() {
		t.Error("LoadedAt is zero")
	}
}

func TestParseError(t *testing.T) {
	_, err := LoadBytes([]byte("endpoint = ["))
	if err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Fatalf("LoadBytes() error = %v, want parse failure", err)
	}
}

func TestHolderSwap(t *testing.T) {
	first := mustLoad(t, minimalConfig(""))
	holder := NewHolder(first)
	if holder.Current() != first {
		t.Fatal("Current() did not return the initial snapshot")
	}

	next, err := holder.Load(writeConfig(t, minimalConfig("port = 9090")))
	if err != nil {
		t.Fatalf("Holder.Load() error = %v", err)
	}
	if !reflect.DeepEqual(next.RestartOnlyChanged, []string{"port"}) {
		t.Fatalf("Holder.Load() restart changes = %v", next.RestartOnlyChanged)
	}
	if holder.Current() != first {
		t.Fatal("Holder.Load() must not swap")
	}

	holder.Swap(next)
	if holder.Current() != next {
		t.Fatal("Swap() did not install the new snapshot")
	}

	var zero Holder
	if zero.Current() != nil {
		t.Fatal("zero Holder.Current() != nil")
	}
}

func TestHolderConcurrentReaders(t *testing.T) {
	first := mustLoad(t, minimalConfig(""))
	second := mustLoad(t, minimalConfig("port = 9090"))
	holder := NewHolder(first)

	var waitGroup sync.WaitGroup
	for index := 0; index < 8; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			for iteration := 0; iteration < 100; iteration++ {
				current := holder.Current()
				if current == nil {
					t.Error("Current() returned nil")
					return
				}
			}
		}()
	}
	for iteration := 0; iteration < 100; iteration++ {
		holder.Swap(second)
		holder.Swap(first)
	}
	waitGroup.Wait()
}
