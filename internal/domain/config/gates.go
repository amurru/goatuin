package config

import (
	"strings"

	"github.com/amurru/goatuin/internal/domain/models"
)

// DefaultsGated clears every field that is only selectable when CLI chat
// options are enabled: the model selection collapses to the catalog default
// and the run preference to Auto. The prompt function is left untouched here;
// llm_selection_disabled clears it separately.
func DefaultsGated(cfg Config) Config {
	cfg.ModelSelection = DefaultModel
	cfg.RunPreference = Auto
	return cfg
}

// LlmSelectionGated restores the llm-selection model behavior: a raw model
// string is parsed with ParseModelLLMSelection (known alias, else passthrough
// rules); no raw model means the catalog default.
func LlmSelectionGated(cfg Config, rawModel *string, catalog models.Catalog) Config {
	if rawModel != nil {
		cfg.ModelSelection = ParseModelLLMSelection(*rawModel, catalog)
	} else {
		cfg.ModelSelection = DefaultModel
	}
	return cfg
}

// LlmSelectionDisabled is the reference standalone gate. Hidden aliases
// (VisibleInCLI false) are selectable only behind llm selection; without the
// flag they decay to the default, matching the lenient handling of
// unrecognized model strings. The prompt function is cleared unconditionally.
//
// This unconditional clear is exactly what goatuin's concise-flag restore
// (RestorePromptFnAfterGate) runs after; the gate itself is ported verbatim.
func LlmSelectionDisabled(cfg Config, catalog models.Catalog) Config {
	if cfg.ModelSelection.Kind == SelectionKnown {
		if !models.VisibleInCLI(catalog, cfg.ModelSelection.Alias) {
			cfg.ModelSelection = DefaultModel
		}
	}
	cfg.PromptFn = nil
	return cfg
}

// ApplyFeatureGates applies the reference feature gates in order: options
// gating first, then the llm-selection branch.
func ApplyFeatureGates(
	cfg Config,
	catalog models.Catalog,
	rawModel *string,
	cliChatOptionsEnabled bool,
	llmSelectionEnabled bool,
) Config {
	if !cliChatOptionsEnabled {
		cfg = DefaultsGated(cfg)
	}

	if llmSelectionEnabled {
		return LlmSelectionGated(cfg, rawModel, catalog)
	}
	return LlmSelectionDisabled(cfg, catalog)
}

// ParseModelLLMSelection parses a raw model string for llm-selection users -
// any model string is accepted and routed through OpenRouter.
//
// If the value is a known alias (e.g. "max"), it resolves normally. Otherwise
// it is treated as an OpenRouter model identifier:
//
//	"openrouter:openai/gpt-4o" -> ("openai/gpt-4o", "openrouter:openai/gpt-4o")
//	"openai/gpt-4o"            -> ("openai/gpt-4o", "openrouter:openai/gpt-4o")
//	"gpt-4o"                   -> ("gpt-4o", "openrouter:gpt-4o")
//
// A different provider prefix passes through unchanged - the caller
// explicitly chose a provider.
func ParseModelLLMSelection(value string, catalog models.Catalog) ModelSelection {
	if providerID := models.Resolve(catalog, value); providerID != nil {
		return KnownModel(value, *providerID)
	}

	if strings.HasPrefix(value, "openrouter:") {
		return CustomModel(trimLeading(value, "openrouter:"), value)
	}
	if strings.Contains(value, ":") {
		return CustomModel(value, value)
	}
	return CustomModel(value, "openrouter:"+value)
}

// trimLeading mirrors Elixir's String.trim_leading/2: it strips repeated
// leading occurrences of the prefix.
func trimLeading(text, prefix string) string {
	for strings.HasPrefix(text, prefix) {
		text = text[len(prefix):]
	}
	return text
}

// RestorePromptFnAfterGate re-establishes the request-decoded prompt function
// after ApplyFeatureGates has run with llm_selection_enabled false.
//
// It is the goatuin addition that implements the operator's concise flag
// (Decision D2/D18). It must be called only after the reference gate and only
// when the operator's prompt_fn key is "concise"; it is deliberately a
// separate, pure post-gate step rather than an llm_selection_enabled flip,
// because that flag would additionally switch model selection to raw-string
// passthrough and turn unknown-alias decay (200) into unresolvable-model
// 400s. The decoder has already dropped values other than "default" and
// "concise", so restoring can only re-establish "concise" or the no-op
// default.
//
// A nil decoded value is a no-op: the gated value is returned unchanged.
func RestorePromptFnAfterGate(gated Config, decodedPromptFn *string) Config {
	if decodedPromptFn == nil {
		return gated
	}
	gated.PromptFn = decodedPromptFn
	return gated
}
