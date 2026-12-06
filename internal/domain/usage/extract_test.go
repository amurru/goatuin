package usage

import (
	"reflect"
	"testing"
)

func report(input, output int) UsageReport {
	return UsageReport{
		InputTokens:  intPtr(input),
		OutputTokens: intPtr(output),
		Present:      true,
	}
}

func reportWith(input, output int, mutate func(*UsageReport)) UsageReport {
	result := report(input, output)
	mutate(&result)
	return result
}

func TestPrefersStreamUsage(t *testing.T) {
	extracted := Extract(report(10, 5), report(99, 99), report(50, 50), Anthropic)
	if extracted.Usage.InputTokens != 10 {
		t.Fatalf("input tokens = %d, want 10", extracted.Usage.InputTokens)
	}
	if extracted.Usage.OutputTokens != 5 {
		t.Fatalf("output tokens = %d, want 5", extracted.Usage.OutputTokens)
	}
	if extracted.Usage.TotalTokens != 15 {
		t.Fatalf("total tokens = %d, want 15", extracted.Usage.TotalTokens)
	}
	if extracted.NoUsageData {
		t.Fatal("NoUsageData = true, want false")
	}
}

func TestFallsBackToMetaThenResponse(t *testing.T) {
	fromMeta := Extract(EmptyReport(), report(7, 3), report(50, 50), Anthropic)
	if fromMeta.Usage.InputTokens != 7 {
		t.Fatalf("meta fallback input = %d, want 7", fromMeta.Usage.InputTokens)
	}

	fromResponse := Extract(EmptyReport(), EmptyReport(), report(50, 50), Anthropic)
	if fromResponse.Usage.InputTokens != 50 {
		t.Fatalf("response fallback input = %d, want 50", fromResponse.Usage.InputTokens)
	}
}

func TestNoSourcesFlagsMissingUsage(t *testing.T) {
	extracted := Extract(EmptyReport(), EmptyReport(), EmptyReport(), Anthropic)
	if !extracted.NoUsageData {
		t.Fatal("NoUsageData = false, want true")
	}
	if !reflect.DeepEqual(extracted.Usage, Zero()) {
		t.Fatalf("usage = %#v, want zero", extracted.Usage)
	}
}

func TestCacheFieldSpellingsUnify(t *testing.T) {
	normalized := reportWith(100, 10, func(r *UsageReport) {
		r.CachedTokens = intPtr(800)
		r.CacheCreationTokens = intPtr(50)
	})
	a := Extract(normalized, EmptyReport(), EmptyReport(), Anthropic)
	if a.Usage.CachedTokens != 800 {
		t.Fatalf("cached tokens = %d, want 800", a.Usage.CachedTokens)
	}
	if a.Usage.CacheCreationTokens != 50 {
		t.Fatalf("cache creation tokens = %d, want 50", a.Usage.CacheCreationTokens)
	}
	if a.Usage.InputTokens != 100 {
		t.Fatalf("input tokens = %d, want 100", a.Usage.InputTokens)
	}
	if a.Usage.TotalTokens != 960 {
		t.Fatalf("total tokens = %d, want 960", a.Usage.TotalTokens)
	}

	wire := reportWith(100, 10, func(r *UsageReport) {
		r.CacheReadInputTokens = intPtr(800)
		r.CacheCreationInputTokens = intPtr(50)
	})
	b := Extract(wire, EmptyReport(), EmptyReport(), Anthropic)
	if b.Usage.CachedTokens != 800 {
		t.Fatalf("wire cached tokens = %d, want 800", b.Usage.CachedTokens)
	}
	if b.Usage.CacheCreationTokens != 50 {
		t.Fatalf("wire cache creation tokens = %d, want 50", b.Usage.CacheCreationTokens)
	}
}

func TestOpenrouterInclusiveInputNormalizes(t *testing.T) {
	inclusive := reportWith(1000, 10, func(r *UsageReport) {
		r.CachedTokens = intPtr(800)
	})
	extracted := Extract(inclusive, EmptyReport(), EmptyReport(), Openrouter)
	if extracted.Usage.InputTokens != 200 {
		t.Fatalf("input tokens = %d, want 200", extracted.Usage.InputTokens)
	}
	if extracted.Usage.TotalTokens != 1010 {
		t.Fatalf("total tokens = %d, want 1010", extracted.Usage.TotalTokens)
	}

	oversubscribed := reportWith(100, 10, func(r *UsageReport) {
		r.CachedTokens = intPtr(800)
	})
	clamped := Extract(oversubscribed, EmptyReport(), EmptyReport(), Openrouter)
	if clamped.Usage.InputTokens != 0 {
		t.Fatalf("clamped input tokens = %d, want 0", clamped.Usage.InputTokens)
	}
}

func TestFireworksInclusiveInputNormalizes(t *testing.T) {
	// Live capture: Fireworks reports prompt_tokens inclusive of cached.
	inclusive := reportWith(2421, 82, func(r *UsageReport) {
		r.CachedTokens = intPtr(2420)
	})
	extracted := Extract(inclusive, EmptyReport(), EmptyReport(), Fireworks)
	if extracted.Usage.InputTokens != 1 {
		t.Fatalf("input tokens = %d, want 1", extracted.Usage.InputTokens)
	}
	if extracted.Usage.CachedTokens != 2420 {
		t.Fatalf("cached tokens = %d, want 2420", extracted.Usage.CachedTokens)
	}
	if extracted.Usage.TotalTokens != 2503 {
		t.Fatalf("total tokens = %d, want 2503", extracted.Usage.TotalTokens)
	}
}

func TestOpenAICompatibleInclusiveInputNormalizes(t *testing.T) {
	inclusive := reportWith(1000, 10, func(r *UsageReport) {
		r.CachedTokens = intPtr(800)
	})
	extracted := Extract(inclusive, EmptyReport(), EmptyReport(), OpenAICompatible)
	if extracted.Usage.InputTokens != 200 {
		t.Fatalf("input tokens = %d, want 200", extracted.Usage.InputTokens)
	}
	if extracted.Usage.TotalTokens != 1010 {
		t.Fatalf("total tokens = %d, want 1010", extracted.Usage.TotalTokens)
	}
}

func TestExplicitIncludesCachedFlagWins(t *testing.T) {
	exclusive := reportWith(100, 10, func(r *UsageReport) {
		r.CachedTokens = intPtr(800)
		r.InputIncludesCached = boolPtr(false)
	})
	extracted := Extract(exclusive, EmptyReport(), EmptyReport(), Openrouter)
	if extracted.Usage.InputTokens != 100 {
		t.Fatalf("input tokens = %d, want 100", extracted.Usage.InputTokens)
	}
}

func TestNilFlagUsesProviderDefault(t *testing.T) {
	// Same numbers, no input_includes_cached flag: Anthropic does not
	// subtract cached tokens; OpenAI-style providers do.
	stream := reportWith(100, 5, func(r *UsageReport) {
		r.CachedTokens = intPtr(40)
	})

	anthropic := Extract(stream, EmptyReport(), EmptyReport(), Anthropic)
	if anthropic.Usage.InputTokens != 100 {
		t.Fatalf("anthropic input tokens = %d, want 100", anthropic.Usage.InputTokens)
	}

	openai := Extract(stream, EmptyReport(), EmptyReport(), OpenAICompatible)
	if openai.Usage.InputTokens != 60 {
		t.Fatalf("openai-compatible input tokens = %d, want 60", openai.Usage.InputTokens)
	}

	other := Extract(stream, EmptyReport(), EmptyReport(), Other)
	if other.Usage.InputTokens != 100 {
		t.Fatalf("other input tokens = %d, want 100", other.Usage.InputTokens)
	}
}

func TestExplicitInclusiveFlagNormalizes(t *testing.T) {
	// input 100, output 5, cached 40, creation 0, flag says inclusive.
	stream := reportWith(100, 5, func(r *UsageReport) {
		r.CachedTokens = intPtr(40)
		r.CacheCreationTokens = intPtr(0)
		r.InputIncludesCached = boolPtr(true)
	})
	extracted := Extract(stream, EmptyReport(), EmptyReport(), Anthropic)
	if extracted.Usage.InputTokens != 60 {
		t.Fatalf("input tokens = %d, want 60", extracted.Usage.InputTokens)
	}
	if extracted.Usage.CachedTokens != 40 {
		t.Fatalf("cached tokens = %d, want 40", extracted.Usage.CachedTokens)
	}
	if extracted.Usage.TotalTokens != 105 {
		t.Fatalf("total tokens = %d, want 105", extracted.Usage.TotalTokens)
	}
}

func TestAnthropicWireSpellingTotal(t *testing.T) {
	wire := reportWith(60, 5, func(r *UsageReport) {
		r.CacheReadInputTokens = intPtr(40)
		r.CacheCreationInputTokens = intPtr(10)
	})
	extracted := Extract(wire, EmptyReport(), EmptyReport(), Anthropic)
	if extracted.Usage.InputTokens != 60 {
		t.Fatalf("input tokens = %d, want 60", extracted.Usage.InputTokens)
	}
	if extracted.Usage.CachedTokens != 40 {
		t.Fatalf("cached tokens = %d, want 40", extracted.Usage.CachedTokens)
	}
	if extracted.Usage.CacheCreationTokens != 10 {
		t.Fatalf("cache creation tokens = %d, want 10", extracted.Usage.CacheCreationTokens)
	}
	if extracted.Usage.TotalTokens != 115 {
		t.Fatalf("total tokens = %d, want 115", extracted.Usage.TotalTokens)
	}
}

func TestProviderCostPrefersMetaAndConverts(t *testing.T) {
	chosen := reportWith(10, 5, func(r *UsageReport) {
		r.Cost = floatPtr(0.5)
	})
	meta := EmptyReport()
	meta.Cost = floatPtr(0.000425)

	extracted := Extract(chosen, meta, EmptyReport(), Openrouter)
	if extracted.Usage.ProviderCost == nil || *extracted.Usage.ProviderCost != 425 {
		t.Fatalf("provider cost = %v, want 425", extracted.Usage.ProviderCost)
	}

	fallback := Extract(chosen, EmptyReport(), EmptyReport(), Openrouter)
	if fallback.Usage.ProviderCost == nil || *fallback.Usage.ProviderCost != 500_000 {
		t.Fatalf("fallback provider cost = %v, want 500000", fallback.Usage.ProviderCost)
	}
}

func TestProviderCostMicrodollars(t *testing.T) {
	meta := EmptyReport()
	meta.Cost = floatPtr(0.000123)
	extracted := Extract(EmptyReport(), meta, EmptyReport(), Openrouter)
	if extracted.Usage.ProviderCost == nil || *extracted.Usage.ProviderCost != 123 {
		t.Fatalf("provider cost = %v, want 123", extracted.Usage.ProviderCost)
	}
}

func TestByokUpstreamCostRecordedSeparately(t *testing.T) {
	byok := reportWith(10, 5, func(r *UsageReport) {
		r.Cost = floatPtr(0.0009)
		r.IsByok = boolPtr(true)
		r.UpstreamCost = floatPtr(0.018)
	})
	extracted := Extract(byok, EmptyReport(), EmptyReport(), Openrouter)
	if extracted.Usage.ProviderCost == nil || *extracted.Usage.ProviderCost != 900 {
		t.Fatalf("provider cost = %v, want 900", extracted.Usage.ProviderCost)
	}
	if extracted.Usage.UpstreamCost == nil || *extracted.Usage.UpstreamCost != 18_000 {
		t.Fatalf("upstream cost = %v, want 18000", extracted.Usage.UpstreamCost)
	}
}

func TestByokUpstreamCostHalfDollar(t *testing.T) {
	byok := reportWith(1, 1, func(r *UsageReport) {
		r.IsByok = boolPtr(true)
		r.UpstreamCost = floatPtr(0.5)
	})
	extracted := Extract(byok, EmptyReport(), EmptyReport(), Openrouter)
	if extracted.Usage.UpstreamCost == nil || *extracted.Usage.UpstreamCost != 500_000 {
		t.Fatalf("upstream cost = %v, want 500000", extracted.Usage.UpstreamCost)
	}
}

func TestNonByokUpstreamCostIsIgnored(t *testing.T) {
	mirrored := reportWith(10, 5, func(r *UsageReport) {
		r.Cost = floatPtr(0.018)
		r.IsByok = boolPtr(false)
		r.UpstreamCost = floatPtr(0.018)
	})
	extracted := Extract(mirrored, EmptyReport(), EmptyReport(), Openrouter)
	if extracted.Usage.ProviderCost == nil || *extracted.Usage.ProviderCost != 18_000 {
		t.Fatalf("provider cost = %v, want 18000", extracted.Usage.ProviderCost)
	}
	if extracted.Usage.UpstreamCost != nil {
		t.Fatalf("upstream cost = %v, want nil", extracted.Usage.UpstreamCost)
	}

	unflagged := reportWith(10, 5, func(r *UsageReport) {
		r.Cost = floatPtr(0.018)
		r.UpstreamCost = floatPtr(0.018)
	})
	unflaggedExtracted := Extract(unflagged, EmptyReport(), EmptyReport(), Openrouter)
	if unflaggedExtracted.Usage.UpstreamCost != nil {
		t.Fatalf("unflagged upstream cost = %v, want nil", unflaggedExtracted.Usage.UpstreamCost)
	}
}

func TestExtractPartial(t *testing.T) {
	if partial := ExtractPartial(EmptyReport(), Anthropic); partial != nil {
		t.Fatalf("ExtractPartial(empty) = %#v, want nil", partial)
	}

	partial := ExtractPartial(report(5, 2), Anthropic)
	if partial == nil {
		t.Fatal("ExtractPartial(present) = nil")
	}
	if partial.InputTokens != 5 || partial.OutputTokens != 2 {
		t.Fatalf("partial = %#v, want input 5 output 2", partial)
	}
}

func TestAggregateSumsAndKeepsCosts(t *testing.T) {
	a := Zero()
	a.InputTokens = 10
	a.OutputTokens = 5
	a.TotalTokens = 15
	a.InputCost = floatPtr(0.1)
	a.ProviderCost = intPtr(100)

	b := Zero()
	b.InputTokens = 1
	b.OutputTokens = 2
	b.TotalTokens = 3
	b.ProviderCost = intPtr(50)

	combined := Aggregate(a, b)
	if combined.InputTokens != 11 {
		t.Fatalf("input tokens = %d, want 11", combined.InputTokens)
	}
	if combined.OutputTokens != 7 {
		t.Fatalf("output tokens = %d, want 7", combined.OutputTokens)
	}
	if combined.TotalTokens != 18 {
		t.Fatalf("total tokens = %d, want 18", combined.TotalTokens)
	}
	if combined.InputCost == nil || *combined.InputCost != 0.1 {
		t.Fatalf("input cost = %v, want 0.1", combined.InputCost)
	}
	if combined.OutputCost != nil {
		t.Fatalf("output cost = %v, want nil", combined.OutputCost)
	}
	if combined.ProviderCost == nil || *combined.ProviderCost != 150 {
		t.Fatalf("provider cost = %v, want 150", combined.ProviderCost)
	}
}

func TestAggregateCostOptionSemantics(t *testing.T) {
	// nil + nil stays nil; Some + nil keeps Some; tokens always sum.
	first := Zero()
	first.InputTokens = 2
	second := Zero()
	second.InputTokens = 3

	combined := Aggregate(first, second)
	if combined.InputCost != nil || combined.OutputCost != nil || combined.TotalCost != nil {
		t.Fatalf("costs = %v/%v/%v, want all nil",
			combined.InputCost, combined.OutputCost, combined.TotalCost)
	}
	if combined.ProviderCost != nil || combined.UpstreamCost != nil {
		t.Fatalf("micro costs = %v/%v, want nil", combined.ProviderCost, combined.UpstreamCost)
	}
	if combined.InputTokens != 5 {
		t.Fatalf("input tokens = %d, want 5", combined.InputTokens)
	}

	third := Zero()
	third.InputCost = floatPtr(1.5)
	kept := Aggregate(third, second)
	if kept.InputCost == nil || *kept.InputCost != 1.5 {
		t.Fatalf("input cost = %v, want 1.5", kept.InputCost)
	}
}
