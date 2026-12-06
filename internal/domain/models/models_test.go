package models

import "testing"

func f64(v float64) *float64 { return &v }

// catalog mirrors the synthetic catalog in domain/models_test.gleam.
func catalog() Catalog {
	return Catalog{
		Models: []ModelAlias{
			{
				Alias:           "quick",
				DisplayName:     "Quick",
				ModelID:         "prov:quick-model",
				Description:     "",
				VisibleInCLI:    true,
				InputTokenMult:  f64(0.5),
				OutputTokenMult: f64(0.25),
			},
			{
				Alias:           "hidden",
				DisplayName:     "Hidden",
				ModelID:         "prov:hidden-model",
				Description:     "",
				VisibleInCLI:    false,
				InputTokenMult:  nil,
				OutputTokenMult: nil,
			},
		},
		DefaultAlias: "quick",
		Pricing:      func(string) *ModelCost { return nil },
	}
}

// sharedCatalog mirrors test/support/catalogs.gleam, the catalog P0-07 and
// P0-08 acceptance criteria use.
func sharedCatalog() Catalog {
	return Catalog{
		Models: []ModelAlias{
			{
				Alias:           "fast",
				DisplayName:     "Fast",
				ModelID:         "fireworks:fast-model",
				Description:     "The default model",
				VisibleInCLI:    true,
				InputTokenMult:  f64(0.5),
				OutputTokenMult: f64(0.25),
			},
			{
				Alias:           "max",
				DisplayName:     "Max",
				ModelID:         "openrouter:provider/max-model",
				Description:     "The premium model",
				VisibleInCLI:    true,
				InputTokenMult:  nil,
				OutputTokenMult: nil,
			},
			{
				Alias:           "experimental",
				DisplayName:     "Experimental",
				ModelID:         "openrouter:provider/experimental-model",
				Description:     "Hidden from the CLI model list",
				VisibleInCLI:    false,
				InputTokenMult:  f64(0.5),
				OutputTokenMult: f64(0.25),
			},
		},
		DefaultAlias: "fast",
		Pricing:      func(string) *ModelCost { return nil },
	}
}

func assertPtrString(t *testing.T, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil, want %q", want)
	}
	if *got != want {
		t.Fatalf("got %q, want %q", *got, want)
	}
}

// Mirrors domain/models_test.gleam::resolve_known_alias_test.
func TestResolveKnownAlias(t *testing.T) {
	assertPtrString(t, Resolve(catalog(), "quick"), "prov:quick-model")
	assertPtrString(t, Resolve(catalog(), "hidden"), "prov:hidden-model")
}

// Mirrors domain/models_test.gleam::resolve_unknown_alias_test.
func TestResolveUnknownAlias(t *testing.T) {
	if got := Resolve(catalog(), "prov:quick-model"); got != nil {
		t.Errorf("Resolve(provider id) = %q, want nil", *got)
	}
	if got := Resolve(catalog(), ""); got != nil {
		t.Errorf("Resolve(\"\") = %q, want nil", *got)
	}
}

// Mirrors domain/models_test.gleam::visible_in_cli_test.
func TestVisibleInCLI(t *testing.T) {
	if !VisibleInCLI(catalog(), "quick") {
		t.Error("visible_in_cli(quick) = false, want true")
	}
	if VisibleInCLI(catalog(), "hidden") {
		t.Error("visible_in_cli(hidden) = true, want false")
	}
	if VisibleInCLI(catalog(), "unknown") {
		t.Error("visible_in_cli(unknown) = true, want false")
	}
}

// Mirrors domain/models_test.gleam::multipliers_for_known_alias_test.
func TestMultipliersForKnownAlias(t *testing.T) {
	want := Multipliers{Input: 0.5, Output: 0.25}
	if got := catalog().Multipliers("quick"); got != want {
		t.Errorf("Multipliers(quick) = %+v, want %+v", got, want)
	}
}

// Mirrors domain/models_test.gleam::multipliers_default_to_one_test.
func TestMultipliersDefaultToOne(t *testing.T) {
	want := Multipliers{Input: 1.0, Output: 1.0}
	if got := catalog().Multipliers("hidden"); got != want {
		t.Errorf("Multipliers(hidden) = %+v, want %+v", got, want)
	}
	if got := catalog().Multipliers("openai/gpt-4o"); got != want {
		t.Errorf("Multipliers(openai/gpt-4o) = %+v, want %+v", got, want)
	}
}

// Acceptance: the test/support/catalogs.gleam synthetic catalog resolves and
// exposes visibility/multipliers exactly as the blueprint requires.
func TestSharedCatalogAcceptance(t *testing.T) {
	cat := sharedCatalog()

	assertPtrString(t, Resolve(cat, "fast"), "fireworks:fast-model")
	if got := Resolve(cat, "nope"); got != nil {
		t.Errorf("Resolve(nope) = %q, want nil", *got)
	}
	if VisibleInCLI(cat, "experimental") {
		t.Error("visible_in_cli(experimental) = true, want false")
	}
	if VisibleInCLI(cat, "unknown") {
		t.Error("visible_in_cli(unknown) = true, want false")
	}

	if got, want := cat.Multipliers("fast"), (Multipliers{Input: 0.5, Output: 0.25}); got != want {
		t.Errorf("Multipliers(fast) = %+v, want %+v", got, want)
	}
	if got, want := cat.Multipliers("max"), (Multipliers{Input: 1.0, Output: 1.0}); got != want {
		t.Errorf("Multipliers(max) = %+v, want %+v", got, want)
	}
}

// Pricing machinery is ported for completeness: the catalog callback is the
// only lookup surface and its result is passed through untouched.
func TestCatalogPricingCallback(t *testing.T) {
	cost := ModelCost{
		Kind:    ModelCostPerToken,
		Pricing: Pricing{InputPricePerMTok: 1_000_000, OutputPricePerMTok: 2_000_000},
	}
	cat := Catalog{
		Models:       []ModelAlias{{Alias: "priced", ModelID: "prov:priced"}},
		DefaultAlias: "priced",
		Pricing: func(modelID string) *ModelCost {
			if modelID == "prov:priced" {
				return &cost
			}
			return nil
		},
	}

	got := cat.Pricing("prov:priced")
	if got == nil {
		t.Fatal("Pricing(prov:priced) = nil, want cost")
	}
	if *got != cost {
		t.Errorf("Pricing = %+v, want %+v", *got, cost)
	}
	if got := cat.Pricing("prov:unknown"); got != nil {
		t.Errorf("Pricing(prov:unknown) = %+v, want nil", *got)
	}
	if cost.Kind != ModelCostPerToken {
		t.Error("cost kind changed")
	}
	if ModelCostNoPerRequest == ModelCostPerToken {
		t.Error("ModelCostNoPerRequest and ModelCostPerToken must differ")
	}
}
