package config

import (
	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/protocol/text"
)

// FromParams decodes a Config from the raw request params. It accepts the
// full params value (not just params.config) because it needs to read both
// the nested config object and the legacy top-level capabilities key.
// Anything malformed - including params that are not a map at all - decays
// to defaults rather than erroring.
func FromParams(params any, catalog models.Catalog) Config {
	cfg := Default()

	if raw, ok := lookupPath(params, "config", "capabilities"); ok {
		cfg.Capabilities = decodeCapabilities(raw)
	}
	if raw, ok := lookupPath(params, "config", "run_preference"); ok {
		cfg.RunPreference = decodeRunPreference(raw)
	}
	if raw, ok := lookupPath(params, "config", "model"); ok {
		cfg.ModelSelection = decodeModel(raw, catalog)
	}
	if raw, ok := lookupPath(params, "config", "prompt_fn"); ok {
		cfg.PromptFn = decodePromptFn(raw)
	}
	if raw, ok := lookupPath(params, "config", "user_contexts"); ok {
		cfg.UserContexts = decodeUserContexts(raw)
	}
	if raw, ok := lookupPath(params, "config", "skills"); ok {
		cfg.Skills = decodeSkills(raw)
	}
	if raw, ok := lookupPath(params, "config", "skills_overflow"); ok {
		cfg.SkillsOverflow = decodeSkillsOverflow(raw)
	}

	legacyCaps := capabilities.New()
	if raw, ok := lookupPath(params, "capabilities"); ok {
		legacyCaps = decodeCapabilities(raw)
	}
	cfg.Capabilities = capabilities.Merge(cfg.Capabilities, legacyCaps)

	return cfg
}

// RawModelFromParams extracts the raw string at config.model, if it is a
// string. This is the value llm-selection gates use for passthrough parsing.
func RawModelFromParams(params any) *string {
	raw, ok := lookupPath(params, "config", "model")
	if !ok {
		return nil
	}
	value, ok := raw.(string)
	if !ok {
		return nil
	}
	return &value
}

// lookupPath walks nested string-keyed maps. A missing key or a non-map at
// any level yields ok == false.
func lookupPath(params any, path ...string) (any, bool) {
	current := params
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// asList converts a decoded JSON list to []any. Direct []string values (from
// Go callers rather than encoding/json) are accepted too.
func asList(value any) ([]any, bool) {
	switch list := value.(type) {
	case []any:
		return list, true
	case []string:
		out := make([]any, len(list))
		for i, item := range list {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

// decodeCapabilities mirrors lenient_capabilities: non-string entries decay
// to "" (dropped by FromList); a non-list value decays to no capabilities.
func decodeCapabilities(value any) capabilities.Capabilities {
	list, ok := asList(value)
	if !ok {
		return capabilities.New()
	}

	wireStrings := make([]string, 0, len(list))
	for _, item := range list {
		if wire, ok := item.(string); ok {
			wireStrings = append(wireStrings, wire)
		} else {
			wireStrings = append(wireStrings, "")
		}
	}
	return capabilities.FromList(wireStrings)
}

func decodeRunPreference(value any) RunPreference {
	wire, ok := value.(string)
	if !ok {
		return Auto
	}
	switch wire {
	case "auto":
		return Auto
	case "suggest":
		return Suggest
	case "run":
		return Run
	default:
		return Auto
	}
}

func decodeModel(value any, catalog models.Catalog) ModelSelection {
	alias, ok := value.(string)
	if !ok {
		return DefaultModel
	}
	providerID := models.Resolve(catalog, alias)
	if providerID == nil {
		return DefaultModel
	}
	return KnownModel(alias, *providerID)
}

func decodePromptFn(value any) *string {
	wire, ok := value.(string)
	if !ok {
		return nil
	}
	switch wire {
	case "default", "concise":
		return &wire
	default:
		return nil
	}
}

// decodeUserContexts takes 10 raw entries before dropping invalid ones,
// matching the reference behavior.
func decodeUserContexts(value any) []UserContext {
	list, ok := asList(value)
	if !ok {
		return []UserContext{}
	}

	if len(list) > 10 {
		list = list[:10]
	}

	out := make([]UserContext, 0, len(list))
	for _, item := range list {
		if context, ok := decodeUserContext(item); ok {
			out = append(out, context)
		}
	}
	return out
}

func decodeUserContext(value any) (UserContext, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return UserContext{}, false
	}
	path, ok := object["path"].(string)
	if !ok {
		return UserContext{}, false
	}
	content, ok := object["data"].(string)
	if !ok {
		return UserContext{}, false
	}
	return UserContext{
		FilePath: truncate(path, 150, "(truncated due to length)"),
		Content:  truncate(content, 10_000, "(truncated due to length)"),
	}, true
}

// decodeSkills takes 50 raw entries before dropping invalid ones.
func decodeSkills(value any) []SkillSummary {
	list, ok := asList(value)
	if !ok {
		return []SkillSummary{}
	}

	if len(list) > 50 {
		list = list[:50]
	}

	out := make([]SkillSummary, 0, len(list))
	for _, item := range list {
		if skill, ok := decodeSkill(item); ok {
			out = append(out, skill)
		}
	}
	return out
}

func decodeSkill(value any) (SkillSummary, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return SkillSummary{}, false
	}
	name, ok := object["name"].(string)
	if !ok {
		return SkillSummary{}, false
	}

	description, _ := object["description"].(string)
	return SkillSummary{
		Name:        truncate(name, 64, ""),
		Description: truncate(description, 1024, ""),
	}, true
}

func decodeSkillsOverflow(value any) *string {
	wire, ok := value.(string)
	if !ok {
		return nil
	}
	truncated := truncate(wire, 500, "")
	return &truncated
}

// truncate counts grapheme clusters (the reference's string.length) and
// appends "... " plus the suffix when the value is longer than the limit.
func truncate(value string, limit int, suffix string) string {
	if text.GraphemeLen(value) <= limit {
		return value
	}
	return text.Truncate(value, limit) + " " + suffix
}
