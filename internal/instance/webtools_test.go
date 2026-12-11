package instance

import (
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/webtools"
)

func loadInstanceConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	content := `endpoint = "http://127.0.0.1:11434/v1"

` + extra + `
[[models]]
alias = "canned"
model = "canned-model"

[[models]]
alias = "remote"
model = "responses-model"
protocol = "responses"
`
	cfg, err := config.LoadBytes([]byte(content))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}
	return cfg
}

// TestWebToolsRegisterPerConfiguredKey mirrors the Elixir
// "web tools register per configured key" test and pins the fixed
// web_search-then-web_scrape registration order.
func TestWebToolsRegisterPerConfiguredKey(t *testing.T) {
	tests := []struct {
		name           string
		webTools       string
		wantSearch     bool
		wantScrape     bool
		wantServerList []string
	}{
		{
			name:           "brave only",
			webTools:       "[web_tools]\nbrave_api_key = \"brave-key\"\n",
			wantSearch:     true,
			wantScrape:     false,
			wantServerList: []string{"web_search"},
		},
		{
			name:           "firecrawl only",
			webTools:       "[web_tools]\nfirecrawl_api_key = \"firecrawl-key\"\n",
			wantSearch:     false,
			wantScrape:     true,
			wantServerList: []string{"web_scrape"},
		},
		{
			name:           "both keys",
			webTools:       "[web_tools]\nbrave_api_key = \"brave-key\"\nfirecrawl_api_key = \"firecrawl-key\"\n",
			wantSearch:     true,
			wantScrape:     true,
			wantServerList: []string{"web_search", "web_scrape"},
		},
		{
			name:           "exa auto-discovered",
			webTools:       "[web_tools]\nexa_api_key = \"exa-key\"\n",
			wantSearch:     true,
			wantServerList: []string{"web_search"},
		},
		{
			name:           "tavily auto-discovered",
			webTools:       "[web_tools]\ntavily_api_key = \"tavily-key\"\n",
			wantSearch:     true,
			wantServerList: []string{"web_search"},
		},
		{
			name:           "searxng auto-discovered",
			webTools:       "[web_tools]\nsearxng_url = \"http://127.0.0.1:8888\"\n",
			wantSearch:     true,
			wantServerList: []string{"web_search"},
		},
		{
			name:           "firecrawl explicit search plus scrape",
			webTools:       "[web_tools]\nweb_search_provider = \"firecrawl\"\nfirecrawl_api_key = \"firecrawl-key\"\n",
			wantSearch:     true,
			wantScrape:     true,
			wantServerList: []string{"web_search", "web_scrape"},
		},
		{
			name:           "duckduckgo explicit",
			webTools:       "[web_tools]\nweb_search_provider = \"duckduckgo\"\n",
			wantSearch:     true,
			wantServerList: []string{"web_search"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			instance := FromConfig(loadInstanceConfig(t, test.webTools))
			if got := instance.IsServerTool("web_search"); got != test.wantSearch {
				t.Errorf("IsServerTool(web_search) = %t, want %t", got, test.wantSearch)
			}
			if got := instance.IsServerTool("web_scrape"); got != test.wantScrape {
				t.Errorf("IsServerTool(web_scrape) = %t, want %t", got, test.wantScrape)
			}
			if got := toolNames(instance, capabilities.New()); !reflect.DeepEqual(got, append([]string{"suggest_command"}, test.wantServerList...)) {
				t.Errorf("ToolList() = %v, want suggest_command + %v", got, test.wantServerList)
			}
		})
	}
}

// TestWebToolsUseInjectedTransport proves the registered executors are the
// P0-20 webtools implementations and that they run over the injected
// transport seam (never a live client).
func TestWebToolsUseInjectedTransport(t *testing.T) {
	var captured *webtools.HTTPRequest
	transport := webtools.Transport(func(_ context.Context, request webtools.HTTPRequest) (webtools.Response, error) {
		copied := request
		captured = &copied
		return webtools.Response{
			Status: 200,
			Body:   `{"web":{"results":[{"title":"Go","url":"https://go.dev","description":"The Go site"}]}}`,
		}, nil
	})

	instance := FromConfig(
		loadInstanceConfig(t, "[web_tools]\nbrave_api_key = \"brave-key\"\n"),
		WithWebTransport(transport),
	)

	result := instance.ExecuteServerTool(context.Background(), turn.ToolCall{
		ID:    "tu_1",
		Name:  "web_search",
		Input: map[string]any{"query": "go language"},
	})
	if result.IsError {
		t.Fatalf("ExecuteServerTool(web_search) = %+v, want success", result)
	}
	if !strings.Contains(result.Result, "<title>Go</title>") {
		t.Fatalf("result = %q, want the shaped Brave result", result.Result)
	}
	if captured == nil {
		t.Fatal("injected transport was not called")
	}
	if !strings.Contains(captured.URL, "q=go%20language") {
		t.Fatalf("transport URL = %q", captured.URL)
	}
	if got := headerValue(captured.Headers, "X-Subscription-Token"); got != "brave-key" {
		t.Fatalf("X-Subscription-Token = %q", got)
	}
}

// TestWebToolsExecutorUsesConfiguredProvider proves the auto-discovered
// provider (not just Brave) is threaded into the registered executor.
func TestWebToolsExecutorUsesConfiguredProvider(t *testing.T) {
	var captured *webtools.HTTPRequest
	transport := webtools.Transport(func(_ context.Context, request webtools.HTTPRequest) (webtools.Response, error) {
		copied := request
		captured = &copied
		return webtools.Response{
			Status: 200,
			Body:   `{"results":[{"title":"Go","url":"https://go.dev","text":"Exa site"}]}`,
		}, nil
	})

	instance := FromConfig(
		loadInstanceConfig(t, "[web_tools]\nexa_api_key = \"exa-key\"\n"),
		WithWebTransport(transport),
	)

	result := instance.ExecuteServerTool(context.Background(), turn.ToolCall{
		ID:    "tu_1",
		Name:  "web_search",
		Input: map[string]any{"query": "go language"},
	})
	if result.IsError {
		t.Fatalf("ExecuteServerTool(web_search) = %+v, want success", result)
	}
	if !strings.Contains(result.Result, "<title>Go</title>") {
		t.Fatalf("result = %q, want the shaped Exa result", result.Result)
	}
	if captured == nil {
		t.Fatal("injected transport was not called")
	}
	if captured.URL != "https://api.exa.ai/search" {
		t.Fatalf("transport URL = %q, want the Exa endpoint", captured.URL)
	}
	if got := headerValue(captured.Headers, "x-api-key"); got != "exa-key" {
		t.Fatalf("x-api-key = %q", got)
	}
}

func headerValue(headers []webtools.Header, name string) string {
	for _, header := range headers {
		if strings.EqualFold(header.Name, name) {
			return header.Value
		}
	}
	return ""
}

// TestWebToolWithoutTransportIsErrorResult proves an explicitly nil transport
// is an error tool result, never a failed turn or a network fallback.
func TestWebToolWithoutTransportIsErrorResult(t *testing.T) {
	instance := FromConfig(
		loadInstanceConfig(t, "[web_tools]\nbrave_api_key = \"brave-key\"\n"),
		WithWebTransport(nil),
	)
	result := instance.ExecuteServerTool(context.Background(), turn.ToolCall{
		ID:    "tu_1",
		Name:  "web_search",
		Input: map[string]any{"query": "go"},
	})
	if !result.IsError {
		t.Fatalf("ExecuteServerTool(web_search) = %+v, want an error result", result)
	}
	if result.Result != webtools.ErrNoTransport.Error() {
		t.Fatalf("result = %q, want %q", result.Result, webtools.ErrNoTransport)
	}
}

// TestWebToolsDefaultToProductionTransport proves the production transport is
// the default when no WithWebTransport option was supplied, while an explicit
// nil injection still selects ErrNoTransport. It does not execute the tool, so
// no network is touched.
func TestWebToolsDefaultToProductionTransport(t *testing.T) {
	configured := FromConfig(loadInstanceConfig(t, "[web_tools]\nbrave_api_key = \"brave-key\"\n"))
	if configured.webTransportSet {
		t.Fatal("webTransportSet = true with no WithWebTransport option")
	}
	if configured.webToolTransport() == nil {
		t.Fatal("webToolTransport() = nil, want the production guarded transport")
	}

	explicitNil := FromConfig(
		loadInstanceConfig(t, "[web_tools]\nbrave_api_key = \"brave-key\"\n"),
		WithWebTransport(nil),
	)
	if !explicitNil.webTransportSet {
		t.Fatal("webTransportSet = false after WithWebTransport(nil)")
	}
	if explicitNil.webToolTransport() != nil {
		t.Fatal("webToolTransport() = non-nil, want the explicit nil to stay ErrNoTransport")
	}
}

// TestBackendFromConfig exercises the per-model backend lookup: chat models
// resolve to a chat-completions provider, responses models resolve to the
// Responses adapter, and unknown IDs report false.
func TestBackendFromConfig(t *testing.T) {
	instance := FromConfig(loadInstanceConfig(t, ""))

	selected, ok := instance.Backend("canned-model", "session-1")
	if !ok {
		t.Fatal("Backend(canned-model) = false, want true")
	}
	if got := selected.Name(); got != "chat_completions" {
		t.Errorf("Name() = %q, want chat_completions", got)
	}
	if got := selected.Model(); got != "canned-model" {
		t.Errorf("Model() = %q, want canned-model", got)
	}

	if _, ok := instance.Backend("unknown-model", "session-1"); ok {
		t.Fatal("Backend(unknown-model) = true, want false")
	}

	selected, ok = instance.Backend("responses-model", "session-1")
	if !ok {
		t.Fatal("Backend(responses-model) = false, want the Responses adapter")
	}
	if got := selected.Name(); got != "responses" {
		t.Errorf("Name() = %q, want responses", got)
	}
	if got := selected.Model(); got != "responses-model" {
		t.Errorf("Model() = %q, want responses-model", got)
	}
}

// TestConfigBackendDuplicateModelIDFirstWins pins L5: when two aliases share a
// provider model ID, the first configured alias's provider is used. This is a
// recorded divergence from the Elixir reference (whose Map makes the last
// duplicate win), chosen to stay consistent with the controller's first-wins
// per-model timing lookup.
func TestConfigBackendDuplicateModelIDFirstWins(t *testing.T) {
	cfg, err := config.LoadBytes([]byte(`endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "first"
model = "shared-model"

[[models]]
alias = "second"
model = "shared-model"
endpoint = "http://127.0.0.1:11435/v1"
`))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	selected, ok := FromConfig(cfg).Backend("shared-model", "session-1")
	if !ok {
		t.Fatal("Backend(shared-model) = false, want true")
	}
	request, err := selected.PrepareRequest(context.Background(), provider.ChatRequest{})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if got := request.URL.Port(); got != "11434" {
		t.Fatalf("duplicate model ID resolved to port %q, want the first alias (11434)", got)
	}
}

// TestConfigBackendResponsesModelCarriesPerModelOptions proves a responses
// model is served and its per-model sampling/reasoning configuration reaches
// the prepared /v1/responses body through the immutable endpoint options
// (P2-01).
func TestConfigBackendResponsesModelCarriesPerModelOptions(t *testing.T) {
	cfg, err := config.LoadBytes([]byte(`endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "remote"
model = "responses-model"
protocol = "responses"
temperature = 0.2
max_tokens = 99
reasoning = { effort = "high", summary = "auto" }
`))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	selected, ok := FromConfig(cfg).Backend("responses-model", "session-1")
	if !ok {
		t.Fatal("Backend(responses-model) = false, want true")
	}
	request, err := selected.PrepareRequest(context.Background(), provider.ChatRequest{})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if got := request.URL.Path; got != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", got)
	}

	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	for _, want := range []string{
		`"stream":true`,
		`"store":false`,
		`"max_output_tokens":99`,
		`"reasoning":{"effort":"high","summary":"auto"}`,
		`"temperature":0.2`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	}
}

// TestPromptSettingsFromConfig proves the TOML prompt settings reach the
// instance unchanged.
func TestPromptSettingsFromConfig(t *testing.T) {
	cfg := loadInstanceConfig(t, "dev_mode = true\nsafety_prompt = \"be careful\"\nextra_guidance = \"use fish\"\n")
	instance := FromConfig(cfg)
	settings := instance.Prompt()
	if !settings.DevMode || settings.SafetyPrompt != "be careful" {
		t.Fatalf("Prompt() = %+v", settings)
	}
	if settings.ExtraGuidance == nil || *settings.ExtraGuidance != "use fish" {
		t.Fatalf("ExtraGuidance = %v", settings.ExtraGuidance)
	}
}
