package usage

import "math"

// Extract builds normalized usage from the candidate sources. Token counts
// come from the first present source (stream, then meta, then response).
// Stream usage is preferred because it is fully normalized and carries the
// input_includes_cached flag; the meta capture exists for OpenRouter's exact
// provider-reported cost and doubles as a token fallback.
func Extract(streamUsage, metaUsage, responseUsage UsageReport, provider Provider) Extracted {
	report := firstPresent([]UsageReport{streamUsage, metaUsage, responseUsage})

	output := intOr(report.OutputTokens, 0)
	cached := intOr(report.CachedTokens, intOr(report.CacheReadInputTokens, 0))
	cacheCreation := intOr(report.CacheCreationTokens, intOr(report.CacheCreationInputTokens, 0))

	// Normalize input to the uncached base. Anthropic reports it that way
	// natively; OpenAI-style providers report input inclusive of cached
	// tokens. Stream usage states which convention applies; sources without
	// the flag fall back on the provider.
	includesCached := provider == Openrouter || provider == Fireworks || provider == OpenAICompatible
	if report.InputIncludesCached != nil {
		includesCached = *report.InputIncludesCached
	}

	input := intOr(report.InputTokens, 0)
	if includesCached {
		input = max(input-cached-cacheCreation, 0)
	}

	return Extracted{
		Usage: Usage{
			InputTokens:         input,
			OutputTokens:        output,
			TotalTokens:         input + cached + cacheCreation + output,
			CachedTokens:        cached,
			CacheCreationTokens: cacheCreation,
			InputCost:           report.InputCost,
			OutputCost:          report.OutputCost,
			TotalCost:           report.TotalCost,
			ProviderCost:        extractProviderCost(metaUsage, report),
			UpstreamCost:        extractUpstreamCost(metaUsage, report),
		},
		NoUsageData: !report.Present,
	}
}

// ExtractPartial normalizes partial usage captured before a stream died. A
// nil result means no usage was recorded for the failing call.
func ExtractPartial(metaUsage UsageReport, provider Provider) *Usage {
	if !metaUsage.Present {
		return nil
	}
	extracted := Extract(EmptyReport(), metaUsage, EmptyReport(), provider)
	return &extracted.Usage
}

// Aggregate sums two usage values. Token counts always sum; costs use
// optional semantics so absent stays distinct from zero.
func Aggregate(current, newUsage Usage) Usage {
	return Usage{
		InputTokens:         current.InputTokens + newUsage.InputTokens,
		OutputTokens:        current.OutputTokens + newUsage.OutputTokens,
		TotalTokens:         current.TotalTokens + newUsage.TotalTokens,
		CachedTokens:        current.CachedTokens + newUsage.CachedTokens,
		CacheCreationTokens: current.CacheCreationTokens + newUsage.CacheCreationTokens,
		InputCost:           sumCost(current.InputCost, newUsage.InputCost),
		OutputCost:          sumCost(current.OutputCost, newUsage.OutputCost),
		TotalCost:           sumCost(current.TotalCost, newUsage.TotalCost),
		ProviderCost:        sumIntCost(current.ProviderCost, newUsage.ProviderCost),
		UpstreamCost:        sumIntCost(current.UpstreamCost, newUsage.UpstreamCost),
	}
}

func firstPresent(reports []UsageReport) UsageReport {
	for _, report := range reports {
		if report.Present {
			return report
		}
	}
	return EmptyReport()
}

// extractProviderCost prefers the late meta capture (where OpenRouter reports
// its exact charge), then the chosen usage report. Stored as micro-dollars.
func extractProviderCost(metaUsage, chosen UsageReport) *int {
	dollars := metaUsage.Cost
	if dollars == nil {
		dollars = chosen.Cost
	}
	if dollars == nil {
		return nil
	}
	micro := toMicrodollars(*dollars)
	return &micro
}

// extractUpstreamCost only records the upstream inference cost when the same
// report says is_byok: on non-BYOK reports it merely mirrors cost and would
// double-count the charge.
func extractUpstreamCost(metaUsage, chosen UsageReport) *int {
	if cost := byokUpstreamCost(metaUsage); cost != nil {
		return cost
	}
	return byokUpstreamCost(chosen)
}

func byokUpstreamCost(report UsageReport) *int {
	if report.IsByok == nil || !*report.IsByok || report.UpstreamCost == nil {
		return nil
	}
	micro := toMicrodollars(*report.UpstreamCost)
	return &micro
}

func toMicrodollars(dollars float64) int {
	return int(math.Round(dollars * 1_000_000.0))
}

func sumCost(a, b *float64) *float64 {
	switch {
	case a != nil && b != nil:
		sum := *a + *b
		return &sum
	case a != nil:
		return a
	case b != nil:
		return b
	default:
		return nil
	}
}

func sumIntCost(a, b *int) *int {
	switch {
	case a != nil && b != nil:
		sum := *a + *b
		return &sum
	case a != nil:
		return a
	case b != nil:
		return b
	default:
		return nil
	}
}

func intOr(value *int, fallback int) int {
	if value == nil {
		return fallback
	}
	return *value
}

func intPtr(value int) *int { return &value }

func floatPtr(value float64) *float64 { return &value }

func boolPtr(value bool) *bool { return &value }
