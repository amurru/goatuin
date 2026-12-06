package instance

import (
	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/webtools"
)

// Backend maps a resolved provider model ID and a session ID to the provider
// that serves that model. A false second result means the instance has no
// backend for the model; the controller turns that into the pre-stream
// unknown-model error. Keys live inside the closure from the config snapshot.
type Backend func(modelID, sessionID string) (provider.Provider, bool)

// PromptSettings is the host-specific system-prompt configuration. The
// built-in prompt (including suggest_command guidance) ships with the engine;
// these are the parts a deployment supplies through TOML.
type PromptSettings struct {
	// DevMode adds the development guidance paragraph.
	DevMode bool
	// SafetyPrompt is appended verbatim to the system prompt.
	SafetyPrompt string
	// ExtraGuidance is a free-form section appended after the built-in
	// prompt and any capability prompt sections. Nil means absent.
	ExtraGuidance *string
}

// Instance is one immutable serving generation. Requests capture it once at
// admission, so an in-flight turn never sees a mid-turn reload.
type Instance struct {
	catalog      models.Catalog
	backend      Backend
	prompt       PromptSettings
	serverTools  []ServerTool
	capabilities []CapabilityBinding
	limiter      Limiter
	recorder     TurnRecorder
	toolResults  ToolResultStore
	observer     Observer

	// webTransport is the injected webtools transport used by the web-tool
	// executors registered from configuration. Blueprint 3.2 keeps net/http
	// out of this package, so the HTTP surface (P1-03) injects
	// httpapi/transport.New() instead of this package importing it.
	webTransport webtools.Transport
}

// Option customizes a composition. Options are applied before FromConfig
// registers configured web tools, so WithWebTransport and WithObserver can
// influence registration.
type Option func(*Instance)

// WithPrompt replaces the prompt settings.
func WithPrompt(settings PromptSettings) Option {
	return func(instance *Instance) {
		instance.prompt = settings
	}
}

// WithWebTransport injects the webtools transport used by server-side web
// tools. A nil transport makes a registered web tool return ErrNoTransport as
// an error tool result rather than touching the network.
func WithWebTransport(transport webtools.Transport) Option {
	return func(instance *Instance) {
		instance.webTransport = transport
	}
}

// WithLimiter replaces the admission limiter.
func WithLimiter(limiter Limiter) Option {
	return func(instance *Instance) {
		instance.limiter = limiter
	}
}

// WithRecorder replaces the inspector recorder.
func WithRecorder(recorder TurnRecorder) Option {
	return func(instance *Instance) {
		if recorder == nil {
			recorder = NullRecorder{}
		}
		instance.recorder = recorder
	}
}

// WithObserver replaces the operational observer.
func WithObserver(observer Observer) Option {
	return func(instance *Instance) {
		if observer == nil {
			observer = NullObserver{}
		}
		instance.observer = observer
	}
}

// WithToolResultStore replaces the server-tool result store.
func WithToolResultStore(store ToolResultStore) Option {
	return func(instance *Instance) {
		instance.toolResults = store
	}
}

// New builds the stateless instance: default prompt settings, no server tools,
// the standard seven capability bindings with no prompt sections, the open
// limiter, the inline tool-result store, the null recorder, and the null
// observer. It mirrors instance.new.
//
// New does not register web tools because it has no configuration to read;
// use FromConfig for the configuration-driven composition.
func New(catalog models.Catalog, backend Backend, options ...Option) *Instance {
	instance := &Instance{
		catalog:      catalog,
		backend:      backend,
		prompt:       PromptSettings{},
		capabilities: standardBindings(),
		limiter:      OpenLimiter(),
		recorder:     NullRecorder{},
		toolResults:  InlineToolResults(),
		observer:     NullObserver{},
	}
	applyOptions(instance, options)
	return instance
}

// FromConfig builds the configuration-driven instance: the catalog and
// per-model backends come from cfg, the prompt settings and web-tool
// registrations follow the TOML keys, and options can supply the observer,
// recorder, and web transport. It is the composition root P1-03 calls.
func FromConfig(cfg *config.Config, options ...Option) *Instance {
	instance := &Instance{
		catalog:      cfg.Catalog(),
		backend:      ConfigBackend(cfg),
		prompt:       PromptSettings{DevMode: cfg.DevMode, SafetyPrompt: cfg.SafetyPrompt, ExtraGuidance: cfg.ExtraGuidance},
		capabilities: standardBindings(),
		limiter:      OpenLimiter(),
		recorder:     NullRecorder{},
		toolResults:  InlineToolResults(),
		observer:     NullObserver{},
	}
	applyOptions(instance, options)
	return instance.registerWebTools(cfg.WebTools)
}

// ConfigBackend builds the per-model provider lookup from the resolved config.
// Only chat-completions models get a provider here; responses models return
// "not ok" until the Responses adapter lands (P2-01). When two chat-completions
// aliases share a model ID, the first configured alias wins. This is a recorded
// divergence from the Elixir reference, whose Map keyed by model makes the last
// duplicate win: the controller's per-model timing lookup is first-wins, so
// keeping the backend first-wins keeps both views consistent, and aliases
// sharing one provider ID with different endpoints are unusual. Pinned by
// TestConfigBackendDuplicateModelIDFirstWins.
func ConfigBackend(cfg *config.Config) Backend {
	providers := make(map[string]provider.Provider, len(cfg.Models))
	for index := range cfg.Models {
		model := &cfg.Models[index]
		if model.Protocol != config.ProtocolChatCompletions {
			continue
		}
		if _, exists := providers[model.ModelID]; exists {
			continue
		}
		providers[model.ModelID] = provider.NewChatCompletions(model.Options)
	}
	return func(modelID, sessionID string) (provider.Provider, bool) {
		selected, ok := providers[modelID]
		return selected, ok
	}
}

// ObserverFromLogger adapts the observability logger to the observer port. A
// nil logger yields the null observer, so composition code never needs a
// conditional.
func ObserverFromLogger(logger *observability.Logger) Observer {
	if logger == nil {
		return NullObserver{}
	}
	return logger
}

var _ Observer = (*observability.Logger)(nil)

func applyOptions(instance *Instance, options []Option) {
	for _, option := range options {
		if option != nil {
			option(instance)
		}
	}
}

// Catalog returns the model catalog this instance serves.
func (i *Instance) Catalog() models.Catalog {
	return i.catalog
}

// Prompt returns the prompt settings.
func (i *Instance) Prompt() PromptSettings {
	return i.prompt
}

// Backend resolves a provider model ID through the configured per-model
// backend. Unknown models report false.
func (i *Instance) Backend(modelID, sessionID string) (provider.Provider, bool) {
	if i.backend == nil {
		return nil, false
	}
	return i.backend(modelID, sessionID)
}

// CheckLimit runs admission control for a user.
func (i *Instance) CheckLimit(userID string) (ChargeTarget, error) {
	return i.limiter.Check(userID)
}

// Credits returns the usage snapshot for a charge target, or nil when none
// exists (the open limiter).
func (i *Instance) Credits(target ChargeTarget) *CreditsSnapshot {
	return i.limiter.Credits(target)
}

// StoreToolResult offers a server-tool result for persistence. A failure means
// the result streams inline; it never fails the turn.
func (i *Instance) StoreToolResult(result StoredToolResult) error {
	return i.toolResults.Store(result)
}

// FetchToolResult hydrates a remote tool-result reference. A miss returns
// false and the caller degrades to a placeholder.
func (i *Instance) FetchToolResult(userID, toolUseID string) (string, bool) {
	return i.toolResults.Fetch(userID, toolUseID)
}

// Recorder returns the inspector recorder (never nil).
func (i *Instance) Recorder() TurnRecorder {
	return i.recorder
}

// Observer returns the operational observer (never nil).
func (i *Instance) Observer() Observer {
	return i.observer
}
