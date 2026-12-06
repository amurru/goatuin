package observability

// This file is the P2-05 hand-rolled metrics registry (blueprint 3.9/P2-05).
//
// It is deliberately built from the observer vocabulary rather than a client
// library: the process already emits every event through instance.Observer, and
// the handful of driver/controller hooks that carry data the observer does not
// (provider label, retry attempts, keepalive writes, request outcomes) feed the
// same registry directly. Exposition is plain Prometheus text produced by
// Text; nothing here imports net/http, so internal/observability stays on the
// P1-13 HTTP-boundary allowlist's excluded side.

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
)

// HistogramBuckets are the shared latency buckets (seconds): Prometheus'
// default set extended through 60s, which spans a slow LLM call and a store
// write without inventing a second scheme.
var HistogramBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// MetricsOptions configures the registry's static labels.
type MetricsOptions struct {
	// Version is the build_info version label. Empty means "devel".
	Version string
	// GOOS and GOARCH override the build_info platform labels. Empty values
	// default to runtime.GOOS and runtime.GOARCH (tests inject fixed values).
	GOOS   string
	GOARCH string
}

// requestKey is one goatuin_requests_total series.
type requestKey struct {
	route   string
	outcome string
}

// llmCallKey is one goatuin_llm_calls_total series.
type llmCallKey struct {
	model    string
	provider string
}

// llmFailureKey is one goatuin_llm_failures_total series.
type llmFailureKey struct {
	model     string
	errorType string
}

// toolCallKey is one goatuin_tool_calls_total series.
type toolCallKey struct {
	tool    string
	isError bool
}

// tokenKey is one goatuin_llm_tokens_total series.
type tokenKey struct {
	model     string
	direction string
}

// histogram is a fixed-bucket cumulative histogram.
type histogram struct {
	buckets []float64
	counts  []uint64
	count   uint64
	sum     float64
}

func newHistogram() histogram {
	return histogram{
		buckets: HistogramBuckets,
		counts:  make([]uint64, len(HistogramBuckets)),
	}
}

// observe records one value. Bucket counts are stored cumulatively, matching
// the Prometheus exposition contract; a value below the first bucket lands in
// every bucket, a value above the last only in the synthetic +Inf bucket.
func (h *histogram) observe(value float64) {
	if value < 0 {
		value = 0
	}
	h.count++
	h.sum += value
	for index, upper := range h.buckets {
		if value <= upper {
			h.counts[index]++
		}
	}
}

// Metrics is the process-wide, concurrency-safe metric registry. A zero value
// is not usable; build one with NewMetrics.
type Metrics struct {
	mu sync.Mutex

	version string
	goos    string
	goarch  string

	requests      map[requestKey]uint64
	llmCalls      map[llmCallKey]uint64
	llmFailures   map[llmFailureKey]uint64
	toolCalls     map[toolCallKey]uint64
	tokens        map[tokenKey]uint64
	retries       map[string]uint64
	keepaliveSent uint64

	inspectorDropped    uint64
	inspectorQueueDepth int64
	storeWrite          histogram
	turnDuration        histogram
	llmTTFT             histogram

	activeTurns int64
}

// NewMetrics builds an empty registry. Only the build_info labels are static;
// every other family appears as soon as its first observation arrives.
func NewMetrics(options MetricsOptions) *Metrics {
	version := options.Version
	if version == "" {
		version = "devel"
	}
	goos := options.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := options.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return &Metrics{
		version:      version,
		goos:         goos,
		goarch:       goarch,
		requests:     make(map[requestKey]uint64),
		llmCalls:     make(map[llmCallKey]uint64),
		llmFailures:  make(map[llmFailureKey]uint64),
		toolCalls:    make(map[toolCallKey]uint64),
		tokens:       make(map[tokenKey]uint64),
		retries:      make(map[string]uint64),
		storeWrite:   newHistogram(),
		turnDuration: newHistogram(),
		llmTTFT:      newHistogram(),
	}
}

// ---------------------------------------------------------------------
// Per-turn observer (structurally instance.Observer)
// ---------------------------------------------------------------------

// Observer is the metrics-facing copy of the instance observer port. It is
// declared here rather than imported from internal/instance because instance
// already imports this package; Go structural interfaces make any
// instance.Observer value assignable to it.
type Observer interface {
	LlmCallStarted(iteration int, model string)
	LlmFirstToken(iteration int, ttft time.Duration)
	LlmCallCompleted(iteration int, duration time.Duration, ttft *time.Duration, outputTokens int)
	LlmCallFailed(iteration int, errorType, detail string, duration time.Duration)
	ServerToolCompleted(name string, duration time.Duration, isError bool)
	TurnCompleted(outcome string, llmCalls int, duration time.Duration, accrued usage.Usage)
	NoUsageData()
}

// Combine fans one observation out to every non-nil observer in order. It lets
// the controller keep the request-scoped logger and the metrics turn observer
// on the same driver callback without a second emitter.
func Combine(observers ...Observer) Observer {
	active := make([]Observer, 0, len(observers))
	for _, observer := range observers {
		if observer != nil {
			active = append(active, observer)
		}
	}
	return multiObserver{observers: active}
}

type multiObserver struct {
	observers []Observer
}

func (m multiObserver) LlmCallStarted(iteration int, model string) {
	for _, observer := range m.observers {
		observer.LlmCallStarted(iteration, model)
	}
}

func (m multiObserver) LlmFirstToken(iteration int, ttft time.Duration) {
	for _, observer := range m.observers {
		observer.LlmFirstToken(iteration, ttft)
	}
}

func (m multiObserver) LlmCallCompleted(iteration int, duration time.Duration, ttft *time.Duration, outputTokens int) {
	for _, observer := range m.observers {
		observer.LlmCallCompleted(iteration, duration, ttft, outputTokens)
	}
}

func (m multiObserver) LlmCallFailed(iteration int, errorType, detail string, duration time.Duration) {
	for _, observer := range m.observers {
		observer.LlmCallFailed(iteration, errorType, detail, duration)
	}
}

func (m multiObserver) ServerToolCompleted(name string, duration time.Duration, isError bool) {
	for _, observer := range m.observers {
		observer.ServerToolCompleted(name, duration, isError)
	}
}

func (m multiObserver) TurnCompleted(outcome string, llmCalls int, duration time.Duration, accrued usage.Usage) {
	for _, observer := range m.observers {
		observer.TurnCompleted(outcome, llmCalls, duration, accrued)
	}
}

func (m multiObserver) NoUsageData() {
	for _, observer := range m.observers {
		observer.NoUsageData()
	}
}

// TurnMetrics is the per-request observer that labels a turn's observations
// with its route, model, and provider. It is the only place the observer port's
// model-less TurnCompleted can still attribute tokens and duration to a model.
type TurnMetrics struct {
	registry *Metrics
	route    string
	model    string
	provider string
}

// NewTurn returns the observer for one turn. route, model, and provider are the
// already-resolved labels (the controller knows them before the stream starts,
// so they never have to be inferred later).
func (m *Metrics) NewTurn(route, model, provider string) *TurnMetrics {
	if m == nil {
		return nil
	}
	return &TurnMetrics{registry: m, route: route, model: model, provider: provider}
}

// modelLabel prefers the resolved model label, falling back to the observed
// one only if the controller did not resolve a model.
func (t *TurnMetrics) modelLabel(observed string) string {
	if t.model != "" {
		return t.model
	}
	return observed
}

// LlmCallStarted implements Observer.
func (t *TurnMetrics) LlmCallStarted(_ int, model string) {
	if t == nil || t.registry == nil {
		return
	}
	t.registry.observeLlmCall(t.modelLabel(model), t.provider)
}

// LlmFirstToken implements Observer by recording the call's TTFT.
func (t *TurnMetrics) LlmFirstToken(_ int, ttft time.Duration) {
	if t == nil || t.registry == nil {
		return
	}
	t.registry.observeTTFT(ttft)
}

// LlmCallCompleted implements Observer. Per-call completion carries only the
// output count; token vectors are recorded at turn completion where the full
// accrued usage is available, so this method intentionally records nothing.
func (*TurnMetrics) LlmCallCompleted(int, time.Duration, *time.Duration, int) {}

// LlmCallFailed implements Observer.
func (t *TurnMetrics) LlmCallFailed(_ int, errorType, _ string, _ time.Duration) {
	if t == nil || t.registry == nil {
		return
	}
	t.registry.observeLlmFailure(t.modelLabel(""), errorType)
}

// ServerToolCompleted implements Observer.
func (t *TurnMetrics) ServerToolCompleted(name string, _ time.Duration, isError bool) {
	if t == nil || t.registry == nil {
		return
	}
	t.registry.observeToolCall(name, isError)
}

// TurnCompleted implements Observer. The accrued usage is the turn's total
// across every LLM call for the (single) resolved model, so it is the right
// source for the per-direction token counters.
func (t *TurnMetrics) TurnCompleted(_ string, _ int, duration time.Duration, accrued usage.Usage) {
	if t == nil || t.registry == nil {
		return
	}
	model := t.modelLabel("")
	t.registry.observeTurnDuration(duration)
	t.registry.observeTokens(model, "input", accrued.InputTokens)
	t.registry.observeTokens(model, "output", accrued.OutputTokens)
	t.registry.observeTokens(model, "cached", accrued.CachedTokens)
	t.registry.observeTokens(model, "cache_creation", accrued.CacheCreationTokens)
}

// NoUsageData implements Observer; it has no metric family of its own.
func (*TurnMetrics) NoUsageData() {}

// ---------------------------------------------------------------------
// Registry-level recording (driver/controller hooks)
// ---------------------------------------------------------------------

// ObserveRequest records one controller-level request outcome. Pre-stream
// failures use "pre_stream_error"; driver outcomes map through
// RequestOutcome.
func (m *Metrics) ObserveRequest(route, outcome string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.requests[requestKey{route: route, outcome: outcome}]++
	m.mu.Unlock()
}

// RequestOutcome maps the driver/inspector outcome vocabulary to the
// requests_total outcome label: credit exhaustion is a failure, and exhausting
// the tool-iteration cap is "iteration_cap".
func RequestOutcome(outcome string) string {
	switch outcome {
	case "success":
		return "success"
	case "paused":
		return "paused"
	case "cancelled":
		return "cancelled"
	case "max_tool_iterations":
		return "iteration_cap"
	default:
		// failed, credit_exhausted, and any defensive fallback.
		return "failed"
	}
}

// ObserveUpstreamRetry records one pre-stream retry attempt for model.
func (m *Metrics) ObserveUpstreamRetry(model string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.retries[model]++
	m.mu.Unlock()
}

// ObserveKeepalive records one successfully written SSE keepalive comment.
func (m *Metrics) ObserveKeepalive() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.keepaliveSent++
	m.mu.Unlock()
}

// ObserveInspectorDrop records one inspector event dropped by the bounded
// queue (P3-06 wires the drop-oldest path; P2-05 owns the family).
func (m *Metrics) ObserveInspectorDrop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.inspectorDropped++
	m.mu.Unlock()
}

// SetInspectorQueueDepth publishes the current inspector persistence queue
// depth (P3-06 producer; P2-05 owns the gauge).
func (m *Metrics) SetInspectorQueueDepth(depth int64) {
	if m == nil {
		return
	}
	if depth < 0 {
		depth = 0
	}
	m.mu.Lock()
	m.inspectorQueueDepth = depth
	m.mu.Unlock()
}

// ObserveStoreWrite records one store write duration (P3 owns the store).
func (m *Metrics) ObserveStoreWrite(duration time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.storeWrite.observe(duration.Seconds())
	m.mu.Unlock()
}

// ActiveTurnStarted increments the in-flight turn gauge at driver start.
func (m *Metrics) ActiveTurnStarted() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.activeTurns++
	m.mu.Unlock()
}

// ActiveTurnFinished decrements the in-flight turn gauge at the terminal
// outcome. It never drops below zero, even if a caller double-finishes.
func (m *Metrics) ActiveTurnFinished() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.activeTurns > 0 {
		m.activeTurns--
	}
	m.mu.Unlock()
}

func (m *Metrics) observeLlmCall(model, provider string) {
	m.mu.Lock()
	m.llmCalls[llmCallKey{model: model, provider: provider}]++
	m.mu.Unlock()
}

func (m *Metrics) observeLlmFailure(model, errorType string) {
	m.mu.Lock()
	m.llmFailures[llmFailureKey{model: model, errorType: errorType}]++
	m.mu.Unlock()
}

func (m *Metrics) observeToolCall(tool string, isError bool) {
	m.mu.Lock()
	m.toolCalls[toolCallKey{tool: tool, isError: isError}]++
	m.mu.Unlock()
}

func (m *Metrics) observeTTFT(ttft time.Duration) {
	m.mu.Lock()
	m.llmTTFT.observe(ttft.Seconds())
	m.mu.Unlock()
}

func (m *Metrics) observeTurnDuration(duration time.Duration) {
	m.mu.Lock()
	m.turnDuration.observe(duration.Seconds())
	m.mu.Unlock()
}

func (m *Metrics) observeTokens(model, direction string, count int) {
	if count < 0 {
		count = 0
	}
	m.mu.Lock()
	m.tokens[tokenKey{model: model, direction: direction}] += uint64(count)
	m.mu.Unlock()
}

// ---------------------------------------------------------------------
// Exposition
// ---------------------------------------------------------------------

// Text renders the whole registry as Prometheus text exposition (version
// 0.0.4). Families are emitted in a fixed order and series within a family are
// sorted, so repeated scrapes of unchanged state are byte-identical.
func (m *Metrics) Text() string {
	if m == nil {
		return ""
	}

	m.mu.Lock()
	var builder strings.Builder

	writeRequestSeries(&builder, m.requests)
	writeLlmCallSeries(&builder, m.llmCalls)
	writeLlmFailureSeries(&builder, m.llmFailures)
	writeToolCallSeries(&builder, m.toolCalls)
	writeHistogram(&builder, "goatuin_turn_duration_seconds", "Turn wall-clock duration in seconds.", m.turnDuration)
	writeHistogram(&builder, "goatuin_llm_ttft_seconds", "Time to first token for an LLM call in seconds.", m.llmTTFT)
	writeTokenSeries(&builder, m.tokens)
	writeUnlabelled(&builder,
		"goatuin_keepalive_sent_total",
		"Total SSE keepalive comment frames successfully sent.",
		"counter",
		m.keepaliveSent,
	)
	writeRetrySeries(&builder, m.retries)
	writeUnlabelled(&builder,
		"goatuin_inspector_dropped_total",
		"Total inspector events dropped by the bounded queue.",
		"counter",
		m.inspectorDropped,
	)
	writeUnlabelled(&builder,
		"goatuin_inspector_queue_depth",
		"Current inspector persistence queue depth.",
		"gauge",
		uint64(m.inspectorQueueDepth),
	)
	writeHistogram(&builder, "goatuin_store_write_seconds", "Store write duration in seconds.", m.storeWrite)
	writeUnlabelled(&builder,
		"goatuin_active_turns",
		"Turns currently in flight.",
		"gauge",
		uint64(m.activeTurns),
	)

	version, goos, goarch := m.version, m.goos, m.goarch
	m.mu.Unlock()

	// Runtime gauges are read live at scrape time; they are not registry state.
	writeUnlabelled(&builder,
		"goatuin_go_goroutines",
		"Current number of goroutines.",
		"gauge",
		uint64(runtime.NumGoroutine()),
	)
	writeUnlabelled(&builder,
		"goatuin_go_mem_alloc_bytes",
		"Bytes of allocated heap objects.",
		"gauge",
		readMemAlloc(),
	)

	builder.WriteString("# HELP goatuin_build_info Build information as a constant 1 gauge.\n")
	builder.WriteString("# TYPE goatuin_build_info gauge\n")
	fmt.Fprintf(&builder,
		"goatuin_build_info{version=\"%s\",goos=\"%s\",goarch=\"%s\"} 1\n",
		escapeLabel(version), escapeLabel(goos), escapeLabel(goarch),
	)

	return builder.String()
}

func readMemAlloc() uint64 {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.Alloc
}

func writeRequestSeries(builder *strings.Builder, series map[requestKey]uint64) {
	builder.WriteString("# HELP goatuin_requests_total Total chat requests by route and outcome.\n")
	builder.WriteString("# TYPE goatuin_requests_total counter\n")
	keys := make([]requestKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].route != keys[j].route {
			return keys[i].route < keys[j].route
		}
		return keys[i].outcome < keys[j].outcome
	})
	for _, key := range keys {
		fmt.Fprintf(builder,
			"goatuin_requests_total{route=\"%s\",outcome=\"%s\"} %d\n",
			escapeLabel(key.route), escapeLabel(key.outcome), series[key],
		)
	}
}

func writeLlmCallSeries(builder *strings.Builder, series map[llmCallKey]uint64) {
	builder.WriteString("# HELP goatuin_llm_calls_total Total LLM calls by model and provider adapter.\n")
	builder.WriteString("# TYPE goatuin_llm_calls_total counter\n")
	keys := make([]llmCallKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].model != keys[j].model {
			return keys[i].model < keys[j].model
		}
		return keys[i].provider < keys[j].provider
	})
	for _, key := range keys {
		fmt.Fprintf(builder,
			"goatuin_llm_calls_total{model=\"%s\",provider=\"%s\"} %d\n",
			escapeLabel(key.model), escapeLabel(key.provider), series[key],
		)
	}
}

func writeLlmFailureSeries(builder *strings.Builder, series map[llmFailureKey]uint64) {
	builder.WriteString("# HELP goatuin_llm_failures_total Total failed LLM calls by model and error type.\n")
	builder.WriteString("# TYPE goatuin_llm_failures_total counter\n")
	keys := make([]llmFailureKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].model != keys[j].model {
			return keys[i].model < keys[j].model
		}
		return keys[i].errorType < keys[j].errorType
	})
	for _, key := range keys {
		fmt.Fprintf(builder,
			"goatuin_llm_failures_total{model=\"%s\",error_type=\"%s\"} %d\n",
			escapeLabel(key.model), escapeLabel(key.errorType), series[key],
		)
	}
}

func writeToolCallSeries(builder *strings.Builder, series map[toolCallKey]uint64) {
	builder.WriteString("# HELP goatuin_tool_calls_total Total completed server tool calls by tool and error status.\n")
	builder.WriteString("# TYPE goatuin_tool_calls_total counter\n")
	keys := make([]toolCallKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].tool != keys[j].tool {
			return keys[i].tool < keys[j].tool
		}
		return !keys[i].isError && keys[j].isError
	})
	for _, key := range keys {
		fmt.Fprintf(builder,
			"goatuin_tool_calls_total{tool=\"%s\",is_error=\"%t\"} %d\n",
			escapeLabel(key.tool), key.isError, series[key],
		)
	}
}

func writeTokenSeries(builder *strings.Builder, series map[tokenKey]uint64) {
	builder.WriteString("# HELP goatuin_llm_tokens_total Total LLM tokens by model and direction.\n")
	builder.WriteString("# TYPE goatuin_llm_tokens_total counter\n")
	keys := make([]tokenKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].model != keys[j].model {
			return keys[i].model < keys[j].model
		}
		return keys[i].direction < keys[j].direction
	})
	for _, key := range keys {
		fmt.Fprintf(builder,
			"goatuin_llm_tokens_total{model=\"%s\",direction=\"%s\"} %d\n",
			escapeLabel(key.model), escapeLabel(key.direction), series[key],
		)
	}
}

func writeRetrySeries(builder *strings.Builder, series map[string]uint64) {
	builder.WriteString("# HELP goatuin_upstream_retries_total Total pre-stream upstream retry attempts by model.\n")
	builder.WriteString("# TYPE goatuin_upstream_retries_total counter\n")
	models := make([]string, 0, len(series))
	for model := range series {
		models = append(models, model)
	}
	sort.Strings(models)
	for _, model := range models {
		fmt.Fprintf(builder,
			"goatuin_upstream_retries_total{model=\"%s\"} %d\n",
			escapeLabel(model), series[model],
		)
	}
}

// writeUnlabelled emits a counter or gauge family with no labels.
func writeUnlabelled(builder *strings.Builder, name, help, metricType string, value uint64) {
	fmt.Fprintf(builder, "# HELP %s %s\n", name, help)
	fmt.Fprintf(builder, "# TYPE %s %s\n", name, metricType)
	fmt.Fprintf(builder, "%s %d\n", name, value)
}

func writeHistogram(builder *strings.Builder, name, help string, h histogram) {
	fmt.Fprintf(builder, "# HELP %s %s\n", name, help)
	fmt.Fprintf(builder, "# TYPE %s histogram\n", name)
	for index, upper := range h.buckets {
		fmt.Fprintf(builder,
			"%s_bucket{le=\"%s\"} %d\n",
			name, formatBucket(upper), h.counts[index],
		)
	}
	fmt.Fprintf(builder, "%s_bucket{le=\"+Inf\"} %d\n", name, h.count)
	fmt.Fprintf(builder, "%s_sum %s\n", name, formatFloat(h.sum))
	fmt.Fprintf(builder, "%s_count %d\n", name, h.count)
}

func formatBucket(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// escapeLabel applies the Prometheus text exposition escaping rules to a label
// value: backslash, double quote, and newline.
func escapeLabel(value string) string {
	if !strings.ContainsAny(value, "\\\"\n") {
		return value
	}
	replacer := strings.NewReplacer(
		"\\", "\\\\",
		"\"", "\\\"",
		"\n", "\\n",
	)
	return replacer.Replace(value)
}
