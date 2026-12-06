// Package models ports Atuin AI core's domain/models.gleam: the model-catalog
// types and alias lookups every downstream component shares.
//
// The catalog itself is deployment configuration; this package owns only the
// shapes and the pure lookups. Pricing and credit multipliers are ported for
// completeness even though goatuin does not bill: the shapes keep the
// instance composition faithful.
package models

// Pricing is per-model pricing in micro-dollars per million tokens:
// $X/MTok -> X * 1_000_000. The fine granularity matters - sub-dollar-per-MTok
// models would round to zero at micro-dollar-per-token resolution.
type Pricing struct {
	InputPricePerMTok  int
	OutputPricePerMTok int
}

// ModelCostKind discriminates the ModelCost sum type.
type ModelCostKind uint8

const (
	// ModelCostPerToken bills per token according to Pricing.
	ModelCostPerToken ModelCostKind = iota
	// ModelCostNoPerRequest bills nothing per request (capacity-billed).
	ModelCostNoPerRequest
)

// ModelCost is how a model's usage is priced. Most models bill per token;
// models served from a dedicated, capacity-billed deployment have no
// per-request cost.
type ModelCost struct {
	Kind    ModelCostKind
	Pricing Pricing
}

// ModelAlias is one catalog entry.
type ModelAlias struct {
	// Alias is the user-facing alias: what the client sends on the wire and
	// what analytics dashboards segment on.
	Alias string
	// DisplayName is the friendly name for the CLI model selector.
	DisplayName string
	// ModelID is the provider-prefixed model ID. Raw provider model IDs from
	// user input are never accepted - only catalog aliases are.
	ModelID string
	// Description is the human-readable CLI help text.
	Description string
	// VisibleInCLI reports whether the alias may be selected without the
	// llm-selection feature flag.
	VisibleInCLI bool
	// InputTokenMult and OutputTokenMult adjust billable token counts when
	// set; nil means the default 1.0.
	InputTokenMult  *float64
	OutputTokenMult *float64
}

// Catalog is the set of models a deployment serves. Aliases are the only
// model identifiers accepted from clients; DefaultAlias must name one of them.
type Catalog struct {
	Models       []ModelAlias
	DefaultAlias string
	// Pricing maps a provider model ID to its cost data for the recorder's
	// computed costs. A nil result means unpriced. Irrelevant under the null
	// recorder.
	Pricing func(modelID string) *ModelCost
}

// Resolve resolves a user-facing alias to its provider model ID. Unknown
// aliases (including raw provider IDs) return nil.
func Resolve(catalog Catalog, alias string) *string {
	for i := range catalog.Models {
		if catalog.Models[i].Alias == alias {
			id := catalog.Models[i].ModelID
			return &id
		}
	}
	return nil
}

// VisibleInCLI reports whether an alias may be selected without the
// llm-selection flag. Unknown aliases are hidden: the caller decides what
// non-selection means (the config gate decays them to the default).
func VisibleInCLI(catalog Catalog, alias string) bool {
	for i := range catalog.Models {
		if catalog.Models[i].Alias == alias {
			return catalog.Models[i].VisibleInCLI
		}
	}
	return false
}

// Multipliers are credit multipliers applied to billable token counts.
type Multipliers struct {
	Input  float64
	Output float64
}

// Multipliers returns the multipliers for a resolved alias. Unknown aliases
// (arbitrary model strings from llm-selection users) bill 1:1 deliberately.
func (catalog Catalog) Multipliers(alias string) Multipliers {
	return MultipliersFor(catalog, alias)
}

// MultipliersFor returns the multipliers for a resolved alias. Unknown aliases
// (arbitrary model strings from llm-selection users) bill 1:1 deliberately.
func MultipliersFor(catalog Catalog, alias string) Multipliers {
	for i := range catalog.Models {
		entry := &catalog.Models[i]
		if entry.Alias != alias {
			continue
		}

		multipliers := Multipliers{Input: 1.0, Output: 1.0}
		if entry.InputTokenMult != nil {
			multipliers.Input = *entry.InputTokenMult
		}
		if entry.OutputTokenMult != nil {
			multipliers.Output = *entry.OutputTokenMult
		}
		return multipliers
	}
	return Multipliers{Input: 1.0, Output: 1.0}
}
