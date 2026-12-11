package config

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
)

// SupportedSchemaVersion is the only TOML schema version this binary knows.
// A file declaring a higher value is refused; a file declaring a lower value
// is refused too because v1 is the first shipped schema.
const SupportedSchemaVersion = 1

// PromptFn is the operator-level concise-prompt switch (D18). It is the only
// intentional prompt-bytes divergence from the reference; "default" reproduces
// the reference bytes exactly.
type PromptFn string

const (
	// PromptFnDefault leaves the request-decoded prompt function alone (off).
	PromptFnDefault PromptFn = "default"
	// PromptFnConcise restores a request-decoded "concise" after the reference
	// feature gate (P1-05 step 4b).
	PromptFnConcise PromptFn = "concise"
)

// Protocol is the upstream wire protocol a model is served over.
type Protocol string

const (
	// ProtocolChatCompletions selects an OpenAI-compatible
	// /v1/chat/completions upstream.
	ProtocolChatCompletions Protocol = "chat_completions"
	// ProtocolResponses selects the OpenAI /v1/responses upstream.
	ProtocolResponses Protocol = "responses"
)

// Reasoning is the per-model reasoning-effort override. Only the keys the
// Responses API understands are carried; the zero value means "unset". It is
// parsed and carried for the Responses adapter (P2-01); the chat-completions
// adapter does not send it.
type Reasoning struct {
	Effort  string
	Summary string
}

// RequestConfig is the global upstream request shape applied to chat-completions
// models: header templates (with {{api_key}} expansion) and extra body fields.
type RequestConfig struct {
	// Headers is nil when the operator configured no [request.headers] table. A
	// nil list means the adapter default (Bearer {{api_key}} when a key is set,
	// no auth header otherwise); an explicit empty table replaces it entirely.
	Headers []openaiendpoint.Header
	// Body carries arbitrary TOML values mapped to JSON, in sorted key order.
	Body []openaiendpoint.Field
}

// SearchProvider names the web_search backend. The zero value means "not
// explicitly configured"; EffectiveSearchProvider resolves it.
type SearchProvider string

const (
	SearchProviderBrave      SearchProvider = "brave"
	SearchProviderFirecrawl  SearchProvider = "firecrawl"
	SearchProviderSearxng    SearchProvider = "searxng"
	SearchProviderExa        SearchProvider = "exa"
	SearchProviderTavily     SearchProvider = "tavily"
	SearchProviderDuckDuckGo SearchProvider = "duckduckgo"
)

// WebToolsConfig holds the server-tool credentials. A missing key disables
// that tool; at least one key is required when [web_tools] is present.
//
// web_scrape is registered whenever FirecrawlAPIKey is set. web_search is
// registered for the effective search provider: the explicit
// SearchProvider when set, otherwise the first configured credential in the
// auto-discovery order (see EffectiveSearchProvider).
type WebToolsConfig struct {
	SearchProvider  SearchProvider
	BraveAPIKey     Secret
	FirecrawlAPIKey Secret
	ExaAPIKey       Secret
	TavilyAPIKey    Secret
	SearxngURL      string
}

// Enabled reports whether at least one web tool is configured.
func (webTools WebToolsConfig) Enabled() bool {
	return webTools.EffectiveSearchProvider() != "" || webTools.FirecrawlAPIKey.IsSet()
}

// EffectiveSearchProvider resolves the web_search backend. An explicit
// SearchProvider wins. Otherwise the first configured credential wins in the
// order brave, exa, tavily, searxng. Firecrawl is deliberately never
// auto-selected: its key alone keeps registering only web_scrape, preserving
// the upstream behavior, and firecrawl search must be requested explicitly.
func (webTools WebToolsConfig) EffectiveSearchProvider() SearchProvider {
	if webTools.SearchProvider != "" {
		return webTools.SearchProvider
	}
	switch {
	case webTools.BraveAPIKey.IsSet():
		return SearchProviderBrave
	case webTools.ExaAPIKey.IsSet():
		return SearchProviderExa
	case webTools.TavilyAPIKey.IsSet():
		return SearchProviderTavily
	case webTools.SearxngURL != "":
		return SearchProviderSearxng
	}
	return ""
}

// AdminConfig is the embedded management UI configuration. Enabled and Prefix
// are restart-only (3.8/D22).
type AdminConfig struct {
	Enabled         bool
	Prefix          string
	SessionTTLHours int
}

// InspectorConfig controls request/turn payload capture (P3-06).
type InspectorConfig struct {
	Content         string
	MaxPayloadBytes int
}

// LogConfig is the slog setup (P1-09).
type LogConfig struct {
	Level  string
	Format string
}

// Model is one fully resolved [[models]] entry. It carries both the raw
// operator shape (endpoint, header templates, body fields) that later adapters
// rebuild their own options from, and the validated chat-completions Options
// used by the openai-compatible adapter.
type Model struct {
	Alias       string
	Name        string
	Description string
	// ModelID is the provider model identifier sent on the wire.
	ModelID string
	// Endpoint is the effective base URL: the per-model endpoint when set,
	// otherwise the global endpoint.
	Endpoint string
	// APIKey is the effective key: the per-model key when set, otherwise the
	// global key. It is already resolved and cached with this snapshot.
	APIKey   Secret
	Protocol Protocol
	// Headers is the effective header template list, sorted by name. It is nil
	// when the adapter default applies.
	Headers []openaiendpoint.Header
	// Body is the effective extra-body field list, in sorted key order.
	Body []openaiendpoint.Field
	// Temperature, MaxTokens, and Reasoning are nil when unset.
	Temperature *float64
	MaxTokens   *int
	Reasoning   *Reasoning
	// TimeoutSeconds is the total per-attempt upstream deadline (default 300).
	TimeoutSeconds int
	// Retries is the pre-stream 429/5xx retry budget (default 2).
	Retries int
	// Options is the validated openai-completions endpoint view. For responses
	// models only URL/DEV-2/header semantics are meaningful; the Path is
	// chat-completions-shaped and the responses adapter builds its own request.
	Options openaiendpoint.Options
}

// String renders a redacted summary of one resolved model. It never prints the
// resolved API key, an expanded Authorization header, or header/body values
// (headers may carry a resolved key and body values are operator data).
// Config.String already renders models without values; this keeps a bare Model
// safe under %v/%+v as well.
func (model Model) String() string {
	temperature := "unset"
	if model.Temperature != nil {
		temperature = fmt.Sprintf("%g", *model.Temperature)
	}
	maxTokens := "unset"
	if model.MaxTokens != nil {
		maxTokens = fmt.Sprintf("%d", *model.MaxTokens)
	}
	return fmt.Sprintf(
		"Model{alias:%q model:%q protocol:%s endpoint:%q api_key:%s temperature:%s max_tokens:%s timeout_seconds:%d retries:%d}",
		model.Alias, model.ModelID, model.Protocol, model.Endpoint, model.APIKey,
		temperature, maxTokens, model.TimeoutSeconds, model.Retries,
	)
}

// GoString keeps %#v from printing the resolved API key or Options headers.
func (model Model) GoString() string {
	return model.String()
}

// Config is the fully resolved, immutable operator configuration snapshot. A
// running process holds one *Config per generation; reloads build a new value
// and swap the pointer atomically (Holder), so in-flight requests never see a
// mid-request change.
type Config struct {
	// SourcePath is the file the snapshot was loaded from (empty for tests).
	SourcePath string
	// LoadedAt is when the snapshot finished validating.
	LoadedAt time.Time

	SchemaVersion int
	Port          int
	Endpoint      string
	DefaultModel  string
	APIKey        Secret
	Request       RequestConfig
	WebTools      WebToolsConfig
	PromptFn      PromptFn
	// DevMode, SafetyPrompt, and ExtraGuidance are the host-specific system
	// prompt inputs (P1-02). DevMode defaults to false, SafetyPrompt to "",
	// and ExtraGuidance to nil (absent); instance.FromConfig threads them
	// into the prompt settings.
	DevMode       bool
	SafetyPrompt  string
	ExtraGuidance *string
	// KeepaliveSeconds is the SSE keepalive cadence (default 15).
	KeepaliveSeconds int
	AuthToken        Secret

	Admin     AdminConfig
	DBPath    string
	Inspector InspectorConfig
	Log       LogConfig

	// RequestBodyLimitMB is the CLI request-body cap (default 16; documented
	// divergence from the reference's 8 MiB/413).
	RequestBodyLimitMB int

	Models []Model

	// RestartOnlyChanged names the restart-only keys whose value differs from
	// the base snapshot this config was loaded against. It is empty for a boot
	// load; P3-08 refuses those values and logs one warning per key.
	RestartOnlyChanged []string
}

// RestartOnlyKeys enumerates the keys that cannot take effect in a running
// process (3.8/D22), in reporting order.
var RestartOnlyKeys = []string{"port", "db_path", "admin.enabled", "admin.prefix"}

// Catalog converts the resolved models into the shared model catalog. Every
// configured alias is visible in the CLI and the configuration selects no
// pricing (goatuin does not bill).
func (config *Config) Catalog() models.Catalog {
	entries := make([]models.ModelAlias, len(config.Models))
	for index, model := range config.Models {
		entries[index] = models.ModelAlias{
			Alias:        model.Alias,
			DisplayName:  model.Name,
			ModelID:      model.ModelID,
			Description:  model.Description,
			VisibleInCLI: true,
		}
	}
	return models.Catalog{Models: entries, DefaultAlias: config.DefaultModel}
}

// LookupModel returns the model entry for an alias.
func (config *Config) LookupModel(alias string) (*Model, bool) {
	for index := range config.Models {
		if config.Models[index].Alias == alias {
			return &config.Models[index], true
		}
	}
	return nil, false
}

// RestartOnlyChanges reports which restart-only keys differ between this
// snapshot and base, in the order of RestartOnlyKeys. log.format is appended
// when it changed: the slog handler type is fixed at boot, so it is refused at
// reload like a restart-only key. It returns nil when base is nil (a boot load
// has nothing to compare against).
func (config *Config) RestartOnlyChanges(base *Config) []string {
	if base == nil {
		return nil
	}
	var changes []string
	if config.Port != base.Port {
		changes = append(changes, "port")
	}
	if config.DBPath != base.DBPath {
		changes = append(changes, "db_path")
	}
	if config.Admin.Enabled != base.Admin.Enabled {
		changes = append(changes, "admin.enabled")
	}
	if normalizeAdminPrefix(config.Admin.Prefix) != normalizeAdminPrefix(base.Admin.Prefix) {
		changes = append(changes, "admin.prefix")
	}
	if config.Log.Format != base.Log.Format {
		changes = append(changes, "log.format")
	}
	return changes
}

// normalizeAdminPrefix mirrors admin.NormalizePrefix for comparison without
// importing the admin package (config sits below it): a missing leading slash
// is added, trailing slashes are dropped, and the root mount normalizes to "".
// A semantically identical rewrite ("/admin/" -> "/admin") is not a change.
func normalizeAdminPrefix(prefix string) string {
	if prefix == "" {
		return "/admin"
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return strings.TrimRight(prefix, "/")
}

// String renders a redacted summary: no secret value and no resolved auth
// header ever reach the output. Use the Secret accessors when a caller truly
// needs a value.
func (config Config) String() string {
	var out strings.Builder
	fmt.Fprintf(&out, "Config{schema_version:%d port:%d endpoint:%q default_model:%q prompt_fn:%q models:[",
		config.SchemaVersion, config.Port, config.Endpoint, config.DefaultModel, config.PromptFn)
	for index, model := range config.Models {
		if index > 0 {
			out.WriteString(" ")
		}
		fmt.Fprintf(&out, "%s(%s,%s)", model.Alias, model.ModelID, model.Protocol)
	}
	fmt.Fprintf(&out, "] api_key:%s auth_token:%s web_tools:%s db_path:%q admin:%t:%s}",
		config.APIKey, config.AuthToken, config.WebTools.summary(),
		config.DBPath, config.Admin.Enabled, config.Admin.Prefix)
	return out.String()
}

// Format routes every fmt verb through the redacted String form so no logging
// path can accidentally print secret material.
func (config Config) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, config.String())
}

func (webTools WebToolsConfig) summary() string {
	return fmt.Sprintf("provider:%s brave:%s firecrawl:%s exa:%s tavily:%s searxng:%t",
		webTools.EffectiveSearchProvider(), webTools.BraveAPIKey, webTools.FirecrawlAPIKey,
		webTools.ExaAPIKey, webTools.TavilyAPIKey, webTools.SearxngURL != "")
}

// Holder owns the active configuration snapshot. The pointer is swapped
// atomically; readers capture Current once per request. The zero value is
// ready (Current returns nil).
type Holder struct {
	current atomic.Pointer[Config]
}

// NewHolder returns a holder seeded with an initial snapshot (which may be
// nil).
func NewHolder(initial *Config) *Holder {
	holder := &Holder{}
	holder.current.Store(initial)
	return holder
}

// Current returns the active immutable snapshot, or nil when none is loaded.
func (holder *Holder) Current() *Config {
	return holder.current.Load()
}

// Swap installs a validated snapshot atomically.
func (holder *Holder) Swap(next *Config) {
	holder.current.Store(next)
}

// Load reads and validates path against the current snapshot, marking any
// restart-only changes, and returns the candidate without swapping it. The
// caller decides whether to apply it (P3-08 refuses the restart-only values).
func (holder *Holder) Load(path string) (*Config, error) {
	return LoadWithBase(path, holder.Current())
}
