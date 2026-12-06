package observability

import (
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
)

// sample is one parsed exposition line.
type sample struct {
	name   string
	labels map[string]string
	value  float64
}

// canonical returns a stable key for duplicate detection: metric name plus
// sorted label pairs.
func (s sample) canonical() string {
	names := make([]string, 0, len(s.labels))
	for name := range s.labels {
		names = append(names, name)
	}
	sort.Strings(names)
	var builder strings.Builder
	builder.WriteString(s.name)
	builder.WriteString("{")
	for index, name := range names {
		if index > 0 {
			builder.WriteString(",")
		}
		builder.WriteString(name)
		builder.WriteString("=")
		builder.WriteString(s.labels[name])
	}
	builder.WriteString("}")
	return builder.String()
}

// exposition is the minimal parser the acceptance criterion asks for: enough
// Prometheus text to check HELP/TYPE, labels, values, and duplicate series.
type exposition struct {
	help    map[string]string
	types   map[string]string
	samples []sample
	byKey   map[string]sample
}

func parseExposition(t *testing.T, text string) exposition {
	t.Helper()
	parsed := exposition{
		help:  make(map[string]string),
		types: make(map[string]string),
		byKey: make(map[string]sample),
	}
	for lineNumber, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# HELP "):
			rest := strings.TrimPrefix(line, "# HELP ")
			name, help, _ := strings.Cut(rest, " ")
			parsed.help[name] = help
			continue
		case strings.HasPrefix(line, "# TYPE "):
			rest := strings.TrimPrefix(line, "# TYPE ")
			name, metricType, _ := strings.Cut(rest, " ")
			parsed.types[name] = metricType
			continue
		}

		parsedSample, ok := parseSample(line)
		if !ok {
			t.Fatalf("line %d is not a valid sample: %q", lineNumber+1, line)
		}
		parsed.samples = append(parsed.samples, parsedSample)
		if _, exists := parsed.byKey[parsedSample.canonical()]; exists {
			t.Fatalf("duplicate series: %s", parsedSample.canonical())
		}
		parsed.byKey[parsedSample.canonical()] = parsedSample
	}
	return parsed
}

func parseSample(line string) (sample, bool) {
	name := line
	rest := ""
	if index := strings.IndexAny(line, "{ "); index >= 0 {
		name = line[:index]
		rest = line[index:]
	}
	if name == "" {
		return sample{}, false
	}

	labels := map[string]string{}
	if strings.HasPrefix(rest, "{") {
		close := strings.Index(rest, "}")
		if close < 0 {
			return sample{}, false
		}
		labelText := rest[1:close]
		rest = strings.TrimSpace(rest[close+1:])
		for _, pair := range splitLabels(labelText) {
			key, value, found := strings.Cut(pair, "=")
			if !found {
				return sample{}, false
			}
			labels[key] = unescapeLabelValue(strings.Trim(value, `"`))
		}
	} else {
		rest = strings.TrimSpace(rest)
	}

	value, err := strconv.ParseFloat(rest, 64)
	if err != nil {
		return sample{}, false
	}
	return sample{name: name, labels: labels, value: value}, true
}

// splitLabels splits a label body on commas outside quoted values.
func splitLabels(body string) []string {
	if body == "" {
		return nil
	}
	var parts []string
	var current strings.Builder
	inQuotes := false
	for _, char := range body {
		switch {
		case char == '"':
			inQuotes = !inQuotes
			current.WriteRune(char)
		case char == ',' && !inQuotes:
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteRune(char)
		}
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}
	return parts
}

func unescapeLabelValue(value string) string {
	replacer := strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n")
	return replacer.Replace(value)
}

// lookup returns the sample for name with exactly the given labels.
func (e exposition) lookup(t *testing.T, name string, labels map[string]string) sample {
	t.Helper()
	key := sample{name: name, labels: labels}.canonical()
	parsed, ok := e.byKey[key]
	if !ok {
		t.Fatalf("missing series %s", key)
	}
	return parsed
}

// histogram returns the bucket/sum/count samples for one unlabelled histogram.
func (e exposition) histogram(t *testing.T, name string) (map[string]sample, sample, sample) {
	t.Helper()
	buckets := make(map[string]sample)
	var sum, count sample
	for _, parsed := range e.samples {
		switch parsed.name {
		case name + "_bucket":
			buckets[parsed.labels["le"]] = parsed
		case name + "_sum":
			sum = parsed
		case name + "_count":
			count = parsed
		}
	}
	if len(buckets) == 0 || sum.name == "" || count.name == "" {
		t.Fatalf("histogram %s is incomplete", name)
	}
	return buckets, sum, count
}

func TestMetricsScriptedTurnIncrementsEveryFamily(t *testing.T) {
	registry := NewMetrics(MetricsOptions{Version: "v9.9.9", GOOS: "linux", GOARCH: "amd64"})
	turn := registry.NewTurn("/api/cli/chat", "gpt-test", "chat_completions")

	// A scripted turn: two LLM calls (one failed), one server tool, then the
	// terminal outcome. The driver would call these observer methods; the test
	// calls them directly so the exposition corpus is deterministic.
	turn.LlmCallStarted(1, "gpt-test")
	turn.LlmFirstToken(1, 120*time.Millisecond)
	turn.LlmCallCompleted(1, 2*time.Second, durationPtr(120*time.Millisecond), 50)
	turn.ServerToolCompleted("web_search", 250*time.Millisecond, false)
	turn.LlmCallStarted(2, "gpt-test")
	turn.LlmCallFailed(2, "upstream_error", "operator detail", 500*time.Millisecond)
	turn.TurnCompleted("success", 2, 3*time.Second, usage.Usage{
		InputTokens:         1200,
		OutputTokens:        340,
		TotalTokens:         1540,
		CachedTokens:        200,
		CacheCreationTokens: 60,
	})

	// Driver/controller hooks the observer port cannot carry.
	registry.ObserveRequest("/api/cli/chat", "success")
	registry.ObserveUpstreamRetry("gpt-test")
	registry.ObserveKeepalive()
	registry.ObserveInspectorDrop()
	registry.SetInspectorQueueDepth(7)
	registry.ObserveStoreWrite(12 * time.Millisecond)
	registry.ActiveTurnStarted()

	parsed := parseExposition(t, registry.Text())

	request := parsed.lookup(t, "goatuin_requests_total", map[string]string{
		"route": "/api/cli/chat", "outcome": "success",
	})
	if request.value != 1 {
		t.Fatalf("requests_total = %v, want 1", request.value)
	}

	calls := parsed.lookup(t, "goatuin_llm_calls_total", map[string]string{
		"model": "gpt-test", "provider": "chat_completions",
	})
	if calls.value != 2 {
		t.Fatalf("llm_calls_total = %v, want 2", calls.value)
	}

	failures := parsed.lookup(t, "goatuin_llm_failures_total", map[string]string{
		"model": "gpt-test", "error_type": "upstream_error",
	})
	if failures.value != 1 {
		t.Fatalf("llm_failures_total = %v, want 1", failures.value)
	}

	tools := parsed.lookup(t, "goatuin_tool_calls_total", map[string]string{
		"tool": "web_search", "is_error": "false",
	})
	if tools.value != 1 {
		t.Fatalf("tool_calls_total = %v, want 1", tools.value)
	}

	wantTokens := map[string]float64{
		"input":          1200,
		"output":         340,
		"cached":         200,
		"cache_creation": 60,
	}
	for direction, want := range wantTokens {
		got := parsed.lookup(t, "goatuin_llm_tokens_total", map[string]string{
			"model": "gpt-test", "direction": direction,
		})
		if got.value != want {
			t.Fatalf("llm_tokens_total %s = %v, want %v", direction, got.value, want)
		}
	}

	for name, want := range map[string]float64{
		"goatuin_keepalive_sent_total":    1,
		"goatuin_inspector_dropped_total": 1,
		"goatuin_inspector_queue_depth":   7,
		"goatuin_active_turns":            1,
	} {
		got := parsed.lookup(t, name, nil)
		if got.value != want {
			t.Fatalf("%s = %v, want %v", name, got.value, want)
		}
	}

	retries := parsed.lookup(t, "goatuin_upstream_retries_total", map[string]string{"model": "gpt-test"})
	if retries.value != 1 {
		t.Fatalf("upstream_retries_total = %v, want 1", retries.value)
	}

	build := parsed.lookup(t, "goatuin_build_info", map[string]string{
		"version": "v9.9.9", "goos": "linux", "goarch": "amd64",
	})
	if build.value != 1 {
		t.Fatalf("build_info = %v, want 1", build.value)
	}

	if goroutines := parsed.lookup(t, "goatuin_go_goroutines", nil); goroutines.value < 1 {
		t.Fatalf("go_goroutines = %v, want at least 1", goroutines.value)
	}
	if alloc := parsed.lookup(t, "goatuin_go_mem_alloc_bytes", nil); alloc.value <= 0 {
		t.Fatalf("go_mem_alloc_bytes = %v, want > 0", alloc.value)
	}

	assertHistogram(t, parsed, "goatuin_turn_duration_seconds", 1, 3)
	assertHistogram(t, parsed, "goatuin_llm_ttft_seconds", 1, 0.12)
	assertHistogram(t, parsed, "goatuin_store_write_seconds", 1, 0.012)
}

func durationPtr(value time.Duration) *time.Duration { return &value }

func assertHistogram(t *testing.T, parsed exposition, name string, wantCount, wantSum float64) {
	t.Helper()
	buckets, sum, count := parsed.histogram(t, name)
	if count.value != wantCount {
		t.Fatalf("%s_count = %v, want %v", name, count.value, wantCount)
	}
	if !almostEqual(sum.value, wantSum) {
		t.Fatalf("%s_sum = %v, want %v", name, sum.value, wantSum)
	}
	if buckets["+Inf"].value != wantCount {
		t.Fatalf("%s +Inf bucket = %v, want count %v", name, buckets["+Inf"].value, wantCount)
	}
}

func almostEqual(left, right float64) bool {
	difference := left - right
	if difference < 0 {
		difference = -difference
	}
	return difference < 1e-9
}

func TestMetricsExpositionIsPrometheusSane(t *testing.T) {
	registry := NewMetrics(MetricsOptions{})
	registry.ObserveRequest("/api/cli/chat", "failed")
	registry.ObserveRequest("/api/cli/chat", "failed")
	registry.ObserveKeepalive()
	turn := registry.NewTurn("/api/cli/chat", "m", "chat_completions")
	turn.LlmCallStarted(1, "m")
	turn.TurnCompleted("failed", 1, time.Second, usage.Zero())

	text := registry.Text()
	parsed := parseExposition(t, text)

	// HELP and TYPE exist for every base family. Histogram samples get their
	// suffix stripped back to the family name.
	expectedFamilies := []string{
		"goatuin_requests_total",
		"goatuin_llm_calls_total",
		"goatuin_llm_failures_total",
		"goatuin_tool_calls_total",
		"goatuin_turn_duration_seconds",
		"goatuin_llm_ttft_seconds",
		"goatuin_llm_tokens_total",
		"goatuin_keepalive_sent_total",
		"goatuin_upstream_retries_total",
		"goatuin_inspector_dropped_total",
		"goatuin_inspector_queue_depth",
		"goatuin_store_write_seconds",
		"goatuin_active_turns",
		"goatuin_go_goroutines",
		"goatuin_go_mem_alloc_bytes",
		"goatuin_build_info",
	}
	for _, family := range expectedFamilies {
		if _, ok := parsed.help[family]; !ok {
			t.Fatalf("missing HELP for %s", family)
		}
		if _, ok := parsed.types[family]; !ok {
			t.Fatalf("missing TYPE for %s", family)
		}
	}

	// Every sample line formats its value as a plain float (the parser
	// already rejects garbage, but the raw text must not use Go-only forms).
	for _, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		field := strings.TrimSpace(line)
		if index := strings.LastIndexByte(field, ' '); index >= 0 {
			field = field[index+1:]
		}
		if _, err := strconv.ParseFloat(field, 64); err != nil {
			t.Fatalf("value %q is not a Prometheus float", field)
		}
	}

	// Counter families must be typed counter; histograms must be typed
	// histogram.
	for _, counter := range []string{
		"goatuin_requests_total",
		"goatuin_llm_calls_total",
		"goatuin_llm_failures_total",
		"goatuin_tool_calls_total",
		"goatuin_llm_tokens_total",
		"goatuin_keepalive_sent_total",
		"goatuin_upstream_retries_total",
		"goatuin_inspector_dropped_total",
	} {
		if parsed.types[counter] != "counter" {
			t.Fatalf("%s TYPE = %q, want counter", counter, parsed.types[counter])
		}
	}
	for _, histogramFamily := range []string{
		"goatuin_turn_duration_seconds",
		"goatuin_llm_ttft_seconds",
		"goatuin_store_write_seconds",
	} {
		if parsed.types[histogramFamily] != "histogram" {
			t.Fatalf("%s TYPE = %q, want histogram", histogramFamily, parsed.types[histogramFamily])
		}
	}

	// Cumulative buckets are monotonic and +Inf equals count.
	for _, histogramFamily := range []string{
		"goatuin_turn_duration_seconds",
		"goatuin_llm_ttft_seconds",
		"goatuin_store_write_seconds",
	} {
		_, _, count := parsed.histogram(t, histogramFamily)
		buckets, _, _ := parsed.histogram(t, histogramFamily)
		previous := 0.0
		for _, upper := range append(append([]float64{}, HistogramBuckets...), 1e18) {
			label := "+Inf"
			if upper != 1e18 {
				label = formatBucket(upper)
			}
			value := buckets[label].value
			if value < previous {
				t.Fatalf("%s bucket %s = %v, want >= %v", histogramFamily, label, value, previous)
			}
			previous = value
		}
		if buckets["+Inf"].value != count.value {
			t.Fatalf("%s +Inf = %v, want count %v", histogramFamily, buckets["+Inf"].value, count.value)
		}
	}
}

func TestRequestOutcomeMapping(t *testing.T) {
	cases := map[string]string{
		"success":             "success",
		"paused":              "paused",
		"failed":              "failed",
		"cancelled":           "cancelled",
		"credit_exhausted":    "failed",
		"max_tool_iterations": "iteration_cap",
		"":                    "failed",
	}
	for input, want := range cases {
		if got := RequestOutcome(input); got != want {
			t.Fatalf("RequestOutcome(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMetricsEmptyRegistryHasAllFamilies(t *testing.T) {
	parsed := parseExposition(t, NewMetrics(MetricsOptions{}).Text())
	for _, family := range []string{
		"goatuin_requests_total",
		"goatuin_llm_calls_total",
		"goatuin_turn_duration_seconds",
		"goatuin_build_info",
	} {
		if _, ok := parsed.types[family]; !ok {
			t.Fatalf("empty registry missing TYPE for %s", family)
		}
	}
	// build_info is constant and always visible.
	if got := parsed.lookup(t, "goatuin_build_info", map[string]string{
		"version": "devel", "goos": runtime.GOOS, "goarch": runtime.GOARCH,
	}); got.value != 1 {
		t.Fatalf("build_info = %v, want 1", got.value)
	}
}

func TestCombineFansOut(t *testing.T) {
	registry := NewMetrics(MetricsOptions{})
	combined := Combine(
		testObserver(func() { registry.ObserveRequest("/x", "success") }),
		registry.NewTurn("/x", "m", "p"),
	)
	combined.LlmCallStarted(1, "m")

	parsed := parseExposition(t, registry.Text())
	if got := parsed.lookup(t, "goatuin_requests_total", map[string]string{"route": "/x", "outcome": "success"}); got.value != 1 {
		t.Fatalf("combined observer did not reach the request recorder: %v", got.value)
	}
	if got := parsed.lookup(t, "goatuin_llm_calls_total", map[string]string{"model": "m", "provider": "p"}); got.value != 1 {
		t.Fatalf("combined observer did not reach the turn metrics: %v", got.value)
	}
}

// testObserver is a minimal Observer that runs one side effect per callback.
type testObserver func()

func (observer testObserver) LlmCallStarted(int, string)                      { observer() }
func (testObserver) LlmFirstToken(int, time.Duration)                         {}
func (testObserver) LlmCallCompleted(int, time.Duration, *time.Duration, int) {}
func (testObserver) LlmCallFailed(int, string, string, time.Duration)         {}
func (testObserver) ServerToolCompleted(string, time.Duration, bool)          {}
func (testObserver) TurnCompleted(string, int, time.Duration, usage.Usage)    {}
func (testObserver) NoUsageData()                                             {}
