package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/domain/models"
)

func f64(v float64) *float64 { return &v }

func strPtr(v string) *string { return &v }

// cat mirrors test/support/catalogs.gleam.
func cat() models.Catalog {
	return models.Catalog{
		Models: []models.ModelAlias{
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
		Pricing:      func(string) *models.ModelCost { return nil },
	}
}

func stringList(values ...string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func nestedConfig(fields map[string]any) map[string]any {
	return map[string]any{"config": fields}
}

func contextItem(path, data any) map[string]any {
	return map[string]any{"path": path, "data": data}
}

func skillItem(name, description any) map[string]any {
	return map[string]any{"name": name, "description": description}
}

// Mirrors domain/config_test.gleam::empty_params_gives_default_test.
func TestEmptyParamsGivesDefault(t *testing.T) {
	got := FromParams(map[string]any{}, cat())
	if !reflect.DeepEqual(got, Default()) {
		t.Errorf("FromParams(empty) = %+v, want %+v", got, Default())
	}
}

// Mirrors domain/config_test.gleam::non_map_params_gives_default_test.
func TestNonMapParamsGivesDefault(t *testing.T) {
	for _, params := range []any{"nope", 42, nil, []any{"x"}} {
		got := FromParams(params, cat())
		if !reflect.DeepEqual(got, Default()) {
			t.Errorf("FromParams(%#v) = %+v, want defaults", params, got)
		}
	}
}

// Mirrors domain/config_test.gleam::non_map_config_gives_default_test.
func TestNonMapConfigGivesDefault(t *testing.T) {
	for _, config := range []any{"not a map", nil, []any{"x"}, 7} {
		params := map[string]any{"config": config}
		got := FromParams(params, cat())
		if !reflect.DeepEqual(got, Default()) {
			t.Errorf("FromParams(config=%#v) = %+v, want defaults", config, got)
		}
	}
}

// Mirrors domain/config_test.gleam::parses_nested_fields_test.
func TestParsesNestedFields(t *testing.T) {
	params := nestedConfig(map[string]any{
		"capabilities":   stringList("client_v1_read_file"),
		"run_preference": "suggest",
		"model":          "fast",
	})

	got := FromParams(params, cat())
	if !got.Capabilities.ReadFile {
		t.Error("capabilities.read_file = false, want true")
	}
	if got.RunPreference != Suggest {
		t.Errorf("run_preference = %v, want Suggest", got.RunPreference)
	}
	want := KnownModel("fast", "fireworks:fast-model")
	if got.ModelSelection != want {
		t.Errorf("model_selection = %+v, want %+v", got.ModelSelection, want)
	}
}

// Mirrors domain/config_test.gleam::invalid_field_values_fall_back_test.
func TestInvalidFieldValuesFallBack(t *testing.T) {
	params := nestedConfig(map[string]any{
		"capabilities":   "not a list",
		"run_preference": 7,
		"model":          []any{},
	})

	got := FromParams(params, cat())
	if got.Capabilities != Default().Capabilities {
		t.Errorf("capabilities = %+v, want defaults", got.Capabilities)
	}
	if got.RunPreference != Auto {
		t.Errorf("run_preference = %v, want Auto", got.RunPreference)
	}
	if got.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", got.ModelSelection)
	}
}

// Mirrors domain/config_test.gleam::rejects_raw_provider_model_ids_test.
func TestRejectsRawProviderModelIDs(t *testing.T) {
	params := nestedConfig(map[string]any{"model": "anthropic:claude-opus-4-6"})

	got := FromParams(params, cat())
	if got.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", got.ModelSelection)
	}
}

// Acceptance: an unknown alias (not merely a provider-prefixed ID) decays to
// the default.
func TestUnknownAliasDecaysToDefault(t *testing.T) {
	for _, alias := range []string{"nope", "openrouter:provider/max-model", ""} {
		params := nestedConfig(map[string]any{"model": alias})
		got := FromParams(params, cat())
		if got.ModelSelection != DefaultModel {
			t.Errorf("model %q -> %+v, want DefaultModel", alias, got.ModelSelection)
		}
	}
}

// Mirrors domain/config_test.gleam::extracts_raw_model_for_llm_selection_test.
func TestExtractsRawModelForLLMSelection(t *testing.T) {
	params := nestedConfig(map[string]any{"model": "openai/gpt-4o"})

	got := RawModelFromParams(params)
	if got == nil || *got != "openai/gpt-4o" {
		t.Fatalf("RawModelFromParams = %v, want openai/gpt-4o", got)
	}
}

// Mirrors domain/config_test.gleam::malformed_config_has_no_raw_model_test.
func TestMalformedConfigHasNoRawModel(t *testing.T) {
	params := map[string]any{"config": "not a map"}

	if got := RawModelFromParams(params); got != nil {
		t.Errorf("RawModelFromParams = %q, want nil", *got)
	}
}

// Mirrors domain/config_test.gleam::unions_legacy_and_nested_capabilities_test.
func TestUnionsLegacyAndNestedCapabilities(t *testing.T) {
	params := map[string]any{
		"capabilities": stringList("client_v1_edit_file"),
		"config":       map[string]any{"capabilities": stringList("client_v1_read_file")},
	}

	got := FromParams(params, cat())
	if !got.Capabilities.ReadFile {
		t.Error("read_file = false, want true")
	}
	if !got.Capabilities.EditFile {
		t.Error("edit_file = false, want true")
	}
}

// Mirrors domain/config_test.gleam::user_contexts_truncate_and_skip_invalid_test.
func TestUserContextsTruncateAndSkipInvalid(t *testing.T) {
	valid := contextItem("~/notes.md", "hello")
	invalid := contextItem(1, "ignored")
	truncated := contextItem(strings.Repeat("p", 200), "x")
	params := nestedConfig(map[string]any{
		"user_contexts": []any{valid, invalid, truncated},
	})

	got := FromParams(params, cat()).UserContexts
	if len(got) != 2 {
		t.Fatalf("user_contexts length = %d, want 2: %+v", len(got), got)
	}

	wantFirst := UserContext{FilePath: "~/notes.md", Content: "hello"}
	if got[0] != wantFirst {
		t.Errorf("first = %+v, want %+v", got[0], wantFirst)
	}
	wantSecondPath := strings.Repeat("p", 150) + "... (truncated due to length)"
	if got[1].FilePath != wantSecondPath {
		t.Errorf("second.file_path length = %d, want %q", len(got[1].FilePath), wantSecondPath)
	}
}

// Mirrors domain/config_test.gleam::user_contexts_take_ten_before_validity_test.
func TestUserContextsTakeTenBeforeValidity(t *testing.T) {
	entries := make([]any, 0, 11)
	for i := 0; i < 10; i++ {
		entries = append(entries, "junk")
	}
	entries = append(entries, contextItem("p", "d"))

	params := nestedConfig(map[string]any{"user_contexts": entries})
	if got := FromParams(params, cat()).UserContexts; len(got) != 0 {
		t.Errorf("user_contexts = %+v, want none (take-10 window is all invalid)", got)
	}
}

// Acceptance: 12 valid entries keep only the first 10.
func TestUserContextsTakeTenOfTwelveValid(t *testing.T) {
	entries := make([]any, 0, 12)
	for i := 0; i < 12; i++ {
		entries = append(entries, contextItem("p"+string(rune('a'+i)), "d"))
	}

	params := nestedConfig(map[string]any{"user_contexts": entries})
	got := FromParams(params, cat()).UserContexts
	if len(got) != 10 {
		t.Fatalf("user_contexts length = %d, want 10", len(got))
	}
	if got[0].FilePath != "pa" || got[9].FilePath != "pj" {
		t.Errorf("kept entries = %q..%q, want pa..pj", got[0].FilePath, got[9].FilePath)
	}
}

// Acceptance: truncation counts grapheme clusters, not bytes or runes.
func TestUserContextTruncationCountsGraphemes(t *testing.T) {
	path := strings.Repeat("é", 151)
	content := strings.Repeat("é", 10_001)
	params := nestedConfig(map[string]any{
		"user_contexts": []any{contextItem(path, content)},
	})

	got := FromParams(params, cat()).UserContexts
	if len(got) != 1 {
		t.Fatalf("user_contexts length = %d, want 1", len(got))
	}
	wantPath := strings.Repeat("é", 150) + "... (truncated due to length)"
	if got[0].FilePath != wantPath {
		t.Errorf("file_path = %q, want %q", got[0].FilePath, wantPath)
	}
	wantContent := strings.Repeat("é", 10_000) + "... (truncated due to length)"
	if got[0].Content != wantContent {
		t.Errorf("content = %q, want %q", got[0].Content, wantContent)
	}
}

// Multi-rune clusters (decomposed accents, ZWJ families, flags) must truncate
// on grapheme boundaries: a rune counter would cut them into visible pieces.
func TestUserContextTruncationGraphemeBoundaries(t *testing.T) {
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	cases := []struct {
		name    string
		cluster string
	}{
		{"decomposed accent", "e\u0301"},
		{"zwj family", family},
		{"flag", "\U0001F1FA\U0001F1F8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := strings.Repeat(tc.cluster, 151)
			content := strings.Repeat(tc.cluster, 10_001)
			params := nestedConfig(map[string]any{
				"user_contexts": []any{contextItem(path, content)},
			})

			got := FromParams(params, cat()).UserContexts
			if len(got) != 1 {
				t.Fatalf("user_contexts length = %d, want 1", len(got))
			}
			wantPath := strings.Repeat(tc.cluster, 150) + "... (truncated due to length)"
			if got[0].FilePath != wantPath {
				t.Errorf("file_path = %q, want %q", got[0].FilePath, wantPath)
			}
			wantContent := strings.Repeat(tc.cluster, 10_000) + "... (truncated due to length)"
			if got[0].Content != wantContent {
				t.Errorf("content = %q, want %q", got[0].Content, wantContent)
			}
		})
	}
}

func TestSkillTruncationGraphemeBoundaries(t *testing.T) {
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	name := strings.Repeat(family, 65)
	description := strings.Repeat("e\u0301", 1025)
	params := nestedConfig(map[string]any{
		"skills": []any{skillItem(name, description)},
	})

	got := FromParams(params, cat()).Skills
	if len(got) != 1 {
		t.Fatalf("skills length = %d, want 1", len(got))
	}
	if want := strings.Repeat(family, 64) + "... "; got[0].Name != want {
		t.Errorf("name = %q, want %q", got[0].Name, want)
	}
	if want := strings.Repeat("e\u0301", 1024) + "... "; got[0].Description != want {
		t.Errorf("description = %q, want %q", got[0].Description, want)
	}
}

func TestSkillsOverflowGraphemeBoundaries(t *testing.T) {
	flag := "\U0001F1FA\U0001F1F8"
	params := nestedConfig(map[string]any{
		"skills_overflow": strings.Repeat(flag, 501),
	})

	got := FromParams(params, cat()).SkillsOverflow
	if got == nil {
		t.Fatal("skills_overflow = nil, want value")
	}
	if want := strings.Repeat(flag, 500) + "... "; *got != want {
		t.Errorf("skills_overflow = %q, want %q", *got, want)
	}
}

// Mirrors domain/config_test.gleam::skills_name_only_gets_empty_description_test.
func TestSkillsNameOnlyGetsEmptyDescription(t *testing.T) {
	params := nestedConfig(map[string]any{
		"skills": []any{
			skillItem("deploy", "ship it"),
			map[string]any{"name": "bare"},
			map[string]any{"description": "no name"},
		},
	})

	got := FromParams(params, cat()).Skills
	want := []SkillSummary{
		{Name: "deploy", Description: "ship it"},
		{Name: "bare", Description: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("skills = %+v, want %+v", got, want)
	}
}

// Mirrors domain/config_test.gleam::skills_overflow_truncates_test.
func TestSkillsOverflowTruncates(t *testing.T) {
	params := nestedConfig(map[string]any{
		"skills_overflow": strings.Repeat("s", 600),
	})

	got := FromParams(params, cat()).SkillsOverflow
	if got == nil {
		t.Fatal("skills_overflow = nil, want value")
	}
	want := strings.Repeat("s", 500) + "... "
	if *got != want {
		t.Errorf("skills_overflow = %q, want %q", *got, want)
	}
}

// Acceptance: 51 skills keep only the first 50.
func TestSkillsTakeFifty(t *testing.T) {
	entries := make([]any, 0, 51)
	for i := 0; i < 51; i++ {
		entries = append(entries, skillItem("skill-"+string(rune('a'+i)), "desc"))
	}

	params := nestedConfig(map[string]any{"skills": entries})
	got := FromParams(params, cat()).Skills
	if len(got) != 50 {
		t.Fatalf("skills length = %d, want 50", len(got))
	}
}

// Mirrors domain/config_test.gleam::llm_selection_known_alias_test.
func TestLLMSelectionKnownAlias(t *testing.T) {
	want := KnownModel("max", "openrouter:provider/max-model")
	if got := ParseModelLLMSelection("max", cat()); got != want {
		t.Errorf("ParseModelLLMSelection(max) = %+v, want %+v", got, want)
	}
}

// Mirrors domain/config_test.gleam::llm_selection_openrouter_prefixed_test.
func TestLLMSelectionOpenrouterPrefixed(t *testing.T) {
	want := CustomModel("openai/gpt-4o", "openrouter:openai/gpt-4o")
	if got := ParseModelLLMSelection("openrouter:openai/gpt-4o", cat()); got != want {
		t.Errorf("ParseModelLLMSelection = %+v, want %+v", got, want)
	}
}

// Mirrors domain/config_test.gleam::llm_selection_other_provider_passthrough_test.
func TestLLMSelectionOtherProviderPassthrough(t *testing.T) {
	want := CustomModel("anthropic:claude-3-opus", "anthropic:claude-3-opus")
	if got := ParseModelLLMSelection("anthropic:claude-3-opus", cat()); got != want {
		t.Errorf("ParseModelLLMSelection = %+v, want %+v", got, want)
	}
}

// Mirrors domain/config_test.gleam::llm_selection_bare_model_routes_openrouter_test.
func TestLLMSelectionBareModelRoutesOpenrouter(t *testing.T) {
	want := CustomModel("gpt-4o", "openrouter:gpt-4o")
	if got := ParseModelLLMSelection("gpt-4o", cat()); got != want {
		t.Errorf("ParseModelLLMSelection = %+v, want %+v", got, want)
	}
}

// Acceptance: repeated openrouter prefixes are stripped repeatedly (Elixir
// trim_leading semantics), while the provider ID keeps the original value.
func TestLLMSelectionRepeatedOpenrouterPrefix(t *testing.T) {
	want := CustomModel("openai/gpt-4o", "openrouter:openrouter:openai/gpt-4o")
	if got := ParseModelLLMSelection("openrouter:openrouter:openai/gpt-4o", cat()); got != want {
		t.Errorf("ParseModelLLMSelection = %+v, want %+v", got, want)
	}
}

// Mirrors domain/config_test.gleam::defaults_gated_strips_option_gated_fields_test.
func TestDefaultsGatedStripsOptionGatedFields(t *testing.T) {
	params := nestedConfig(map[string]any{
		"run_preference": "suggest",
		"model":          "fast",
		"prompt_fn":      "concise",
	})

	gated := DefaultsGated(FromParams(params, cat()))
	if gated.RunPreference != Auto {
		t.Errorf("run_preference = %v, want Auto", gated.RunPreference)
	}
	if gated.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", gated.ModelSelection)
	}
	if gated.PromptFn == nil || *gated.PromptFn != "concise" {
		t.Errorf("prompt_fn = %v, want concise (defaults_gated keeps it)", gated.PromptFn)
	}
}

// Mirrors domain/config_test.gleam::llm_selection_gated_restores_custom_model_test.
func TestLLMSelectionGatedRestoresCustomModel(t *testing.T) {
	params := nestedConfig(map[string]any{
		"run_preference": "suggest",
		"model":          "openai/gpt-4o",
		"prompt_fn":      "concise",
	})

	gated := LlmSelectionGated(
		DefaultsGated(FromParams(params, cat())),
		strPtr("openai/gpt-4o"),
		cat(),
	)
	if gated.RunPreference != Auto {
		t.Errorf("run_preference = %v, want Auto", gated.RunPreference)
	}
	want := CustomModel("openai/gpt-4o", "openrouter:openai/gpt-4o")
	if gated.ModelSelection != want {
		t.Errorf("model_selection = %+v, want %+v", gated.ModelSelection, want)
	}
	if gated.PromptFn == nil || *gated.PromptFn != "concise" {
		t.Errorf("prompt_fn = %v, want concise", gated.PromptFn)
	}
}

// Mirrors domain/config_test.gleam::without_llm_selection_clears_prompt_fn_test.
func TestWithoutLLMSelectionClearsPromptFn(t *testing.T) {
	params := nestedConfig(map[string]any{"prompt_fn": "concise"})

	gated := LlmSelectionDisabled(FromParams(params, cat()), cat())
	if gated.PromptFn != nil {
		t.Errorf("prompt_fn = %q, want nil", *gated.PromptFn)
	}
}

// Mirrors domain/config_test.gleam::without_llm_selection_hidden_alias_decays_to_default_test.
func TestWithoutLLMSelectionHiddenAliasDecaysToDefault(t *testing.T) {
	params := nestedConfig(map[string]any{"model": "experimental"})

	gated := LlmSelectionDisabled(FromParams(params, cat()), cat())
	if gated.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", gated.ModelSelection)
	}
}

// Mirrors domain/config_test.gleam::without_llm_selection_visible_alias_survives_test.
func TestWithoutLLMSelectionVisibleAliasSurvives(t *testing.T) {
	params := nestedConfig(map[string]any{"model": "max"})

	gated := LlmSelectionDisabled(FromParams(params, cat()), cat())
	want := KnownModel("max", "openrouter:provider/max-model")
	if gated.ModelSelection != want {
		t.Errorf("model_selection = %+v, want %+v", gated.ModelSelection, want)
	}
}

// Mirrors domain/config_test.gleam::with_llm_selection_hidden_alias_survives_test.
func TestWithLLMSelectionHiddenAliasSurvives(t *testing.T) {
	params := nestedConfig(map[string]any{"model": "experimental"})

	gated := LlmSelectionGated(FromParams(params, cat()), strPtr("experimental"), cat())
	want := KnownModel("experimental", "openrouter:provider/experimental-model")
	if gated.ModelSelection != want {
		t.Errorf("model_selection = %+v, want %+v", gated.ModelSelection, want)
	}
}

// Acceptance: only "default" and "concise" survive prompt_fn decoding.
func TestPromptFnDecodesKnownValuesOnly(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want *string
	}{
		{"default", "default", strPtr("default")},
		{"concise", "concise", strPtr("concise")},
		{"unknown", "banana", nil},
		{"non-string", 7, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FromParams(nestedConfig(map[string]any{"prompt_fn": tc.raw}), cat()).PromptFn
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("prompt_fn = %v, want %v", got, tc.want)
			}
		})
	}
}

// Acceptance: ApplyFeatureGates applies options gating before the
// llm-selection branch.
func TestApplyFeatureGatesOptionsDisabled(t *testing.T) {
	params := nestedConfig(map[string]any{
		"run_preference": "suggest",
		"model":          "max",
		"prompt_fn":      "concise",
	})

	gated := ApplyFeatureGates(FromParams(params, cat()), cat(), nil, false, false)
	if gated.RunPreference != Auto {
		t.Errorf("run_preference = %v, want Auto", gated.RunPreference)
	}
	if gated.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", gated.ModelSelection)
	}
	if gated.PromptFn != nil {
		t.Errorf("prompt_fn = %q, want nil (llm selection disabled clears it)", *gated.PromptFn)
	}
}

// Acceptance: the post-gate restore matrix (goatuin addition; no upstream
// mirror).
func TestRestorePromptFnAfterGateMatrix(t *testing.T) {
	cases := []struct {
		name    string
		gated   *string
		decoded *string
		want    *string
	}{
		{"cleared then concise", nil, strPtr("concise"), strPtr("concise")},
		{"cleared then default", nil, strPtr("default"), strPtr("default")},
		{"cleared and decoded nil stays nil", nil, nil, nil},
		{"kept then decoded nil is a no-op", strPtr("concise"), nil, strPtr("concise")},
		{"kept then decoded overrides", strPtr("concise"), strPtr("default"), strPtr("default")},
		{"default then concise", strPtr("default"), strPtr("concise"), strPtr("concise")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gated := Default()
			gated.ModelSelection = KnownModel("max", "openrouter:provider/max-model")
			gated.RunPreference = Suggest
			gated.PromptFn = tc.gated

			got := RestorePromptFnAfterGate(gated, tc.decoded)
			if !reflect.DeepEqual(got.PromptFn, tc.want) {
				t.Errorf("prompt_fn = %v, want %v", got.PromptFn, tc.want)
			}
			// The restore must not touch any other field.
			if got.ModelSelection != gated.ModelSelection {
				t.Errorf("model_selection = %+v, want unchanged %+v", got.ModelSelection, gated.ModelSelection)
			}
			if got.RunPreference != gated.RunPreference {
				t.Errorf("run_preference = %v, want unchanged %v", got.RunPreference, gated.RunPreference)
			}
			if got.Capabilities != gated.Capabilities {
				t.Errorf("capabilities changed: %+v", got.Capabilities)
			}
		})
	}
}

// D18 trap: the concise restore must not change unknown-alias decay. Flipping
// llm_selection_enabled would turn the reference's DefaultModel decay into a
// CustomModel passthrough; the post-gate restore keeps DefaultModel.
func TestConciseRestoreDoesNotChangeUnknownAliasDecay(t *testing.T) {
	params := nestedConfig(map[string]any{
		"model":     "gpt-4o",
		"prompt_fn": "concise",
	})
	decoded := FromParams(params, cat())
	if decoded.ModelSelection != DefaultModel {
		t.Fatalf("decoded model_selection = %+v, want DefaultModel", decoded.ModelSelection)
	}
	if decoded.PromptFn == nil || *decoded.PromptFn != "concise" {
		t.Fatalf("decoded prompt_fn = %v, want concise", decoded.PromptFn)
	}
	rawModel := RawModelFromParams(params)
	if rawModel == nil || *rawModel != "gpt-4o" {
		t.Fatalf("raw model = %v, want gpt-4o", rawModel)
	}

	// The reference standalone gate: llm_selection_enabled = false.
	gated := ApplyFeatureGates(decoded, cat(), rawModel, true, false)
	if gated.ModelSelection != DefaultModel {
		t.Fatalf("gated model_selection = %+v, want DefaultModel", gated.ModelSelection)
	}
	if gated.PromptFn != nil {
		t.Fatalf("gated prompt_fn = %q, want nil (gate clears it)", *gated.PromptFn)
	}

	// The safe concise-flag path: restore only prompt_fn.
	restored := RestorePromptFnAfterGate(gated, decoded.PromptFn)
	if restored.ModelSelection != DefaultModel {
		t.Errorf("restored model_selection = %+v, want DefaultModel (decay preserved)", restored.ModelSelection)
	}
	if restored.PromptFn == nil || *restored.PromptFn != "concise" {
		t.Errorf("restored prompt_fn = %v, want concise", restored.PromptFn)
	}

	// Trap: the forbidden llm_selection_enabled flip changes the same request
	// from default decay to raw-string passthrough.
	flipped := ApplyFeatureGates(decoded, cat(), rawModel, true, true)
	wantFlipped := CustomModel("gpt-4o", "openrouter:gpt-4o")
	if flipped.ModelSelection != wantFlipped {
		t.Fatalf("flipped model_selection = %+v, want %+v", flipped.ModelSelection, wantFlipped)
	}
	if flipped.ModelSelection == restored.ModelSelection {
		t.Fatal("gate flip and restore path produced the same model selection; the trap is not pinned")
	}
}

// D18 trap, hidden-alias variant: the restore must not resurrect an alias the
// disabled gate decayed, even though enabling the flag would keep it.
func TestConciseRestoreDoesNotResurrectHiddenAlias(t *testing.T) {
	params := nestedConfig(map[string]any{
		"model":     "experimental",
		"prompt_fn": "concise",
	})
	decoded := FromParams(params, cat())
	wantKnown := KnownModel("experimental", "openrouter:provider/experimental-model")
	if decoded.ModelSelection != wantKnown {
		t.Fatalf("decoded model_selection = %+v, want %+v", decoded.ModelSelection, wantKnown)
	}

	gated := ApplyFeatureGates(decoded, cat(), strPtr("experimental"), true, false)
	if gated.ModelSelection != DefaultModel {
		t.Fatalf("gated model_selection = %+v, want DefaultModel", gated.ModelSelection)
	}

	restored := RestorePromptFnAfterGate(gated, decoded.PromptFn)
	if restored.ModelSelection != DefaultModel {
		t.Errorf("restored model_selection = %+v, want DefaultModel", restored.ModelSelection)
	}
	if restored.PromptFn == nil || *restored.PromptFn != "concise" {
		t.Errorf("restored prompt_fn = %v, want concise", restored.PromptFn)
	}

	flipped := ApplyFeatureGates(decoded, cat(), strPtr("experimental"), true, true)
	if flipped.ModelSelection != wantKnown {
		t.Fatalf("flipped model_selection = %+v, want %+v", flipped.ModelSelection, wantKnown)
	}
	if flipped.ModelSelection == restored.ModelSelection {
		t.Fatal("hidden alias was resurrected by the restore path")
	}
}

// Acceptance: resolved alias/provider ID apply the catalog default.
func TestResolvedAliasAndProviderID(t *testing.T) {
	cfg := Default()
	if got := ResolvedAlias(cfg, cat()); got != "fast" {
		t.Errorf("ResolvedAlias(default) = %q, want fast", got)
	}
	if got := ResolvedProviderID(cfg, cat()); got == nil || *got != "fireworks:fast-model" {
		t.Errorf("ResolvedProviderID(default) = %v, want fireworks:fast-model", got)
	}

	cfg.ModelSelection = KnownModel("max", "openrouter:provider/max-model")
	if got := ResolvedAlias(cfg, cat()); got != "max" {
		t.Errorf("ResolvedAlias(max) = %q, want max", got)
	}
	if got := ResolvedProviderID(cfg, cat()); got == nil || *got != "openrouter:provider/max-model" {
		t.Errorf("ResolvedProviderID(max) = %v", got)
	}
}

// Acceptance: a catalog whose default alias does not resolve yields no
// provider ID.
func TestResolvedProviderIDUnresolvableDefault(t *testing.T) {
	broken := cat()
	broken.DefaultAlias = "missing"

	if got := ResolvedProviderID(Default(), broken); got != nil {
		t.Errorf("ResolvedProviderID = %q, want nil", *got)
	}
}

// Guard: Default() must be all-false capabilities and Auto/DefaultModel.
func TestDefaultShape(t *testing.T) {
	got := Default()
	if got.Capabilities != capabilities.New() {
		t.Errorf("capabilities = %+v, want none", got.Capabilities)
	}
	if got.RunPreference != Auto {
		t.Errorf("run_preference = %v, want Auto", got.RunPreference)
	}
	if got.ModelSelection != DefaultModel {
		t.Errorf("model_selection = %+v, want DefaultModel", got.ModelSelection)
	}
	if got.AppVersion != nil || got.PromptFn != nil || got.SkillsOverflow != nil {
		t.Errorf("optional pointers should be nil: %+v", got)
	}
	if len(got.UserContexts) != 0 || len(got.Skills) != 0 {
		t.Errorf("lists should be empty: %+v", got)
	}
}
