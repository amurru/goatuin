// Package config ports Atuin AI core's domain/config.gleam: the typed,
// leniently decoded per-request CLI chat configuration and the feature gates
// applied to it before a turn starts.
//
// The wire form is the optional "config" object on a POST /api/cli/chat
// request body. Every field is optional, unknown keys are ignored, and any
// field whose value has the wrong shape falls back to its default, so older
// clients (that send no config at all) and newer clients both work.
//
// The legacy top-level "capabilities" list is also decoded and unioned with
// the nested list, per the frozen backward-compatibility contract.
package config

import (
	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/domain/models"
)

// RunPreference is the client's requested balance between suggesting and
// running commands.
type RunPreference uint8

const (
	// Auto lets the model decide (the default).
	Auto RunPreference = iota
	// Suggest always suggests a command.
	Suggest
	// Run prefers executing commands.
	Run
)

// UserContext is one client-supplied context file.
type UserContext struct {
	FilePath string
	Content  string
}

// SkillSummary is one client-supplied skill summary.
type SkillSummary struct {
	Name        string
	Description string
}

// ModelSelectionKind discriminates the ModelSelection union.
type ModelSelectionKind uint8

const (
	// SelectionDefault means the catalog's default alias is used.
	SelectionDefault ModelSelectionKind = iota
	// SelectionKnown is a catalog alias resolved at decode time.
	SelectionKnown
	// SelectionCustom is an arbitrary model string (llm-selection only).
	SelectionCustom
)

// ModelSelection is the request's model choice, mirroring the Gleam
// DefaultModel | KnownModel(alias, provider_id) | CustomModel(name,
// provider_id) union.
type ModelSelection struct {
	Kind       ModelSelectionKind
	Alias      string
	ProviderID string
}

// DefaultModel is the zero selection: use the catalog default.
var DefaultModel = ModelSelection{Kind: SelectionDefault}

// KnownModel builds a selection for a catalog alias resolved to its provider
// model ID.
func KnownModel(alias, providerID string) ModelSelection {
	return ModelSelection{Kind: SelectionKnown, Alias: alias, ProviderID: providerID}
}

// CustomModel builds a selection for an arbitrary model string, available
// only behind the llm-selection feature flag.
func CustomModel(name, providerID string) ModelSelection {
	return ModelSelection{Kind: SelectionCustom, Alias: name, ProviderID: providerID}
}

// Config is the typed per-request CLI chat configuration. All fields are
// optional on the wire and decay to their defaults.
type Config struct {
	AppVersion     *string
	Capabilities   capabilities.Capabilities
	RunPreference  RunPreference
	ModelSelection ModelSelection
	PromptFn       *string
	UserContexts   []UserContext
	Skills         []SkillSummary
	SkillsOverflow *string
}

// Default returns the all-defaults configuration.
func Default() Config {
	return Config{
		AppVersion:     nil,
		Capabilities:   capabilities.New(),
		RunPreference:  Auto,
		ModelSelection: DefaultModel,
		PromptFn:       nil,
		UserContexts:   []UserContext{},
		Skills:         []SkillSummary{},
		SkillsOverflow: nil,
	}
}

// ResolvedAlias returns the alias (or custom-model name) the request resolves
// to, applying the catalog's default when the client did not select one, so
// analytics and traces label default-model sessions correctly.
func ResolvedAlias(cfg Config, catalog models.Catalog) string {
	switch cfg.ModelSelection.Kind {
	case SelectionKnown, SelectionCustom:
		return cfg.ModelSelection.Alias
	default:
		return catalog.DefaultAlias
	}
}

// ResolvedProviderID returns the provider model ID the request will actually
// use, applying the catalog default alias when the client did not select one.
// It returns nil only when the catalog's default alias does not resolve in
// the catalog - a deployment configuration error the caller rejects the
// request over.
func ResolvedProviderID(cfg Config, catalog models.Catalog) *string {
	switch cfg.ModelSelection.Kind {
	case SelectionKnown, SelectionCustom:
		providerID := cfg.ModelSelection.ProviderID
		return &providerID
	default:
		return models.Resolve(catalog, catalog.DefaultAlias)
	}
}
