package usage

// Provider identifies the upstream usage convention.
type Provider int

const (
	Anthropic Provider = iota
	Openrouter
	Fireworks
	// OpenAICompatible is a custom OpenAI-compatible endpoint (Ollama,
	// vLLM, ...): OpenAI usage conventions, no provider-cost reporting.
	OpenAICompatible
	Other
)

// UsageReport is one provider-reported usage payload, decoded leniently at the
// boundary. Cache fields arrive under two spellings depending on the source:
// normalized (cached_tokens, cache_creation_tokens) in stream usage, but the
// meta capture can carry the raw Anthropic wire names.
type UsageReport struct {
	InputTokens  *int
	OutputTokens *int

	CachedTokens             *int
	CacheReadInputTokens     *int
	CacheCreationTokens      *int
	CacheCreationInputTokens *int
	InputIncludesCached      *bool
	InputCost                *float64
	OutputCost               *float64
	TotalCost                *float64
	Cost                     *float64
	IsByok                   *bool
	UpstreamCost             *float64
	Present                  bool
}

// EmptyReport returns a usage report that is not present.
func EmptyReport() UsageReport {
	return UsageReport{}
}

// Usage is the normalized usage map recorded for analytics and sent to the
// client in the done event. InputTokens is always the uncached base.
type Usage struct {
	InputTokens         int      `json:"input_tokens"`
	OutputTokens        int      `json:"output_tokens"`
	TotalTokens         int      `json:"total_tokens"`
	CachedTokens        int      `json:"cached_tokens"`
	CacheCreationTokens int      `json:"cache_creation_tokens"`
	InputCost           *float64 `json:"input_cost"`
	OutputCost          *float64 `json:"output_cost"`
	TotalCost           *float64 `json:"total_cost"`
	ProviderCost        *int     `json:"provider_cost"`
	UpstreamCost        *int     `json:"upstream_cost"`
}

// Zero returns a usage with all token counts zero and all costs absent.
func Zero() Usage {
	return Usage{}
}

// Extracted is the normalized usage plus the boundary's missing-usage flag.
type Extracted struct {
	Usage       Usage
	NoUsageData bool
}
