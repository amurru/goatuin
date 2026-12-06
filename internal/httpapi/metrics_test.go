package httpapi

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/driver"
	webtransport "github.com/amurru/goatuin/internal/httpapi/transport"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

// populatedMetrics builds a registry with one scripted turn and every
// registry-only family so the endpoint test proves the whole exposition.
func populatedMetrics() *observability.Metrics {
	registry := observability.NewMetrics(observability.MetricsOptions{
		Version: "v1.2.3",
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	turn := registry.NewTurn("/api/cli/chat", "gpt-test", "chat_completions")
	turn.LlmCallStarted(1, "gpt-test")
	turn.LlmFirstToken(1, 120*time.Millisecond)
	turn.LlmCallCompleted(1, 2*time.Second, durationPointer(120*time.Millisecond), 50)
	turn.ServerToolCompleted("web_search", 250*time.Millisecond, false)
	turn.LlmCallStarted(2, "gpt-test")
	turn.LlmCallFailed(2, "upstream_error", "detail", 500*time.Millisecond)
	turn.TurnCompleted("success", 2, 3*time.Second, usage.Usage{
		InputTokens:         1200,
		OutputTokens:        340,
		TotalTokens:         1540,
		CachedTokens:        200,
		CacheCreationTokens: 60,
	})
	registry.ObserveRequest("/api/cli/chat", "success")
	registry.ObserveUpstreamRetry("gpt-test")
	registry.ObserveKeepalive()
	registry.ObserveInspectorDrop()
	registry.SetInspectorQueueDepth(7)
	registry.ObserveStoreWrite(12 * time.Millisecond)
	registry.ActiveTurnStarted()
	return registry
}

func durationPointer(value time.Duration) *time.Duration { return &value }

func TestMetricsHandlerDeniesUnauthenticated(t *testing.T) {
	registry := observability.NewMetrics(observability.MetricsOptions{})
	handler := NewMetricsHandler(MetricsOptions{Registry: registry})

	recorder := httptest.NewRecorder()
	handler.ServeMetrics(recorder, httptest.NewRequest(http.MethodGet, RouteMetrics, nil))

	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusFound)
	}
	if location := recorder.Header().Get("Location"); location != "/admin/login" {
		t.Fatalf("Location = %q, want /admin/login", location)
	}

	// An explicit deny checker behaves the same as the nil default.
	denied := NewMetricsHandler(MetricsOptions{
		Registry: registry,
		Auth:     func(*http.Request) bool { return false },
	})
	recorder = httptest.NewRecorder()
	denied.ServeMetrics(recorder, httptest.NewRequest(http.MethodGet, RouteMetrics, nil))
	if recorder.Code != http.StatusFound {
		t.Fatalf("explicit deny status = %d, want %d", recorder.Code, http.StatusFound)
	}
}

func TestMetricsHandlerServesAllowedExposition(t *testing.T) {
	registry := populatedMetrics()
	handler := NewMetricsHandler(MetricsOptions{
		Registry: registry,
		Auth: func(request *http.Request) bool {
			return request.Header.Get("Cookie") == "admin_session=ok"
		},
	})

	request := httptest.NewRequest(http.MethodGet, RouteMetrics, nil)
	request.Header.Set("Cookie", "admin_session=ok")
	recorder := httptest.NewRecorder()
	handler.ServeMetrics(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); got != metricsContentType {
		t.Fatalf("Content-Type = %q, want %q", got, metricsContentType)
	}
	body := recorder.Body.String()

	// Every family's HELP line proves the full exposition is present.
	for _, family := range []string{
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
	} {
		if !strings.Contains(body, "# HELP "+family+" ") {
			t.Fatalf("body missing HELP for %s:\n%s", family, body)
		}
		if !strings.Contains(body, "# TYPE "+family+" ") {
			t.Fatalf("body missing TYPE for %s:\n%s", family, body)
		}
	}

	wantLines := []string{
		`goatuin_requests_total{route="/api/cli/chat",outcome="success"} 1`,
		`goatuin_llm_calls_total{model="gpt-test",provider="chat_completions"} 2`,
		`goatuin_llm_failures_total{model="gpt-test",error_type="upstream_error"} 1`,
		`goatuin_tool_calls_total{tool="web_search",is_error="false"} 1`,
		`goatuin_llm_tokens_total{model="gpt-test",direction="input"} 1200`,
		`goatuin_llm_tokens_total{model="gpt-test",direction="output"} 340`,
		`goatuin_llm_tokens_total{model="gpt-test",direction="cached"} 200`,
		`goatuin_llm_tokens_total{model="gpt-test",direction="cache_creation"} 60`,
		`goatuin_keepalive_sent_total 1`,
		`goatuin_upstream_retries_total{model="gpt-test"} 1`,
		`goatuin_inspector_dropped_total 1`,
		`goatuin_inspector_queue_depth 7`,
		`goatuin_active_turns 1`,
		`goatuin_turn_duration_seconds_count 1`,
		`goatuin_llm_ttft_seconds_count 1`,
		`goatuin_store_write_seconds_count 1`,
		`goatuin_build_info{version="v1.2.3",goos="linux",goarch="amd64"} 1`,
	}
	for _, line := range wantLines {
		if !strings.Contains(body, line) {
			t.Fatalf("body missing %q:\n%s", line, body)
		}
	}

	// A denied request never reaches the exposition.
	recorder = httptest.NewRecorder()
	handler.ServeMetrics(recorder, httptest.NewRequest(http.MethodGet, RouteMetrics, nil))
	if recorder.Code != http.StatusFound || strings.Contains(recorder.Body.String(), "goatuin_requests_total") {
		t.Fatalf("denied request status = %d body = %q", recorder.Code, recorder.Body.String())
	}
}

func TestMetricsMountedOnServerWithAllowChecker(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	registry := populatedMetrics()
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Metrics = registry
		options.MetricsAuth = func(*http.Request) bool { return true }
	})

	allowed := perform(server, http.MethodGet, RouteMetrics, "", nil)
	if allowed.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", allowed.Code)
	}
	if !strings.Contains(allowed.Body.String(), "goatuin_requests_total") {
		t.Fatalf("mounted endpoint body = %q", allowed.Body.String())
	}

	// Wrong method keeps D4's 404 JSON through the method-less fallback.
	wrongMethod := perform(server, http.MethodPost, RouteMetrics, "", nil)
	if wrongMethod.Code != http.StatusNotFound {
		t.Fatalf("POST /metrics status = %d, want 404", wrongMethod.Code)
	}
}

func TestMetricsMountedOnServerDeniesByDefault(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Metrics = populatedMetrics()
	})

	recorder := perform(server, http.MethodGet, RouteMetrics, "", nil)
	if recorder.Code != http.StatusFound {
		t.Fatalf("GET /metrics status = %d, want %d", recorder.Code, http.StatusFound)
	}
	if location := recorder.Header().Get("Location"); location != "/admin/login" {
		t.Fatalf("Location = %q, want /admin/login", location)
	}
}

func TestMetricsSinkCountsOnlyDeliveredKeepalives(t *testing.T) {
	registry := observability.NewMetrics(observability.MetricsOptions{})
	inner := newSSESink(httptest.NewRecorder(), "session", nil, nil, fixedNow, 0)
	sink := newMetricsSink(inner, registry)

	sink.SendKeepalive()
	if inner.disconnect {
		t.Fatal("keepalive unexpectedly disconnected the sink")
	}

	// A terminal turn and an explicit disconnect must not count.
	inner.terminal = true
	sink.SendKeepalive()
	inner.terminal = false
	inner.disconnect = true
	sink.SendKeepalive()

	body := registry.Text()
	if !strings.Contains(body, "goatuin_keepalive_sent_total 1") {
		t.Fatalf("keepalive count = %q", body)
	}
}

// e2eMetricsStart boots the same full stack as e2eStartStack but installs the
// process metrics registry on both the instance (so the controller records) and
// the server (so /metrics serves it), with a permissive test allow checker.
func e2eMetricsStart(t *testing.T, toml string, registry *observability.Metrics) *e2eStack {
	t.Helper()

	cfg, err := appconfig.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	logger := discardLogger(t)
	build := instance.FromConfig(cfg,
		instance.WithObserver(instance.ObserverFromLogger(logger)),
		instance.WithWebTransport(webtransport.New()),
		instance.WithMetrics(registry),
	)

	runner := driver.New(nil,
		driver.WithTotalTimeout(10*time.Second),
		driver.WithInactivityTimeout(5*time.Second),
		driver.WithRetryBackoff(5*time.Millisecond, 5*time.Millisecond),
	)

	handler, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: build}),
		Logger:         logger,
		Now:            fixedNow,
		Chat:           NewController(runner, logger),
		Models:         NewModels(),
		Metrics:        registry,
		MetricsAuth:    func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatalf("httpapi.New() error = %v", err)
	}

	server := httptest.NewServer(handler.Handler())
	t.Cleanup(server.Close)

	return &e2eStack{config: cfg, instance: build, handler: handler, server: server}
}

// metricsRequestSeries returns the goatuin_requests_total sample lines so a
// cardinality assertion does not depend on the live runtime gauges.
func metricsRequestSeries(body string) []string {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "goatuin_requests_total{") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestMetricsTurnWiringScrapesRealTurn proves the controller wiring P2-05's
// acceptance depends on: a real successful turn and a real pre-stream failure
// through ServeChat are reflected in the scraped registry with the resolved
// model/provider/route labels, and an unknown route adds no series.
func TestMetricsTurnWiringScrapesRealTurn(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	registry := observability.NewMetrics(observability.MetricsOptions{
		Version: "v-test",
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	stack := e2eMetricsStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), registry)

	// One successful turn through the real controller/driver.
	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("successful turn status = %d, want 200", response.StatusCode)
	}
	if strings.Contains(body, "event: error") || !strings.Contains(body, "event: done") {
		t.Fatalf("successful turn did not complete; body = %q", body)
	}

	// One pre-stream failure through ServeChat: missing messages is a 400 before
	// the stream starts, so it records pre_stream_error and no LLM call.
	failed, failedBody := e2eChat(t, stack, `{}`)
	if failed.StatusCode != http.StatusBadRequest {
		t.Fatalf("pre-stream failure status = %d, want 400", failed.StatusCode)
	}
	if !strings.Contains(failedBody, `"error":"invalid_request"`) {
		t.Fatalf("pre-stream failure body = %q, want invalid_request", failedBody)
	}

	scrape := func() string {
		t.Helper()
		scraped, text := e2eDo(t, http.MethodGet, stack.server.URL+RouteMetrics, "", map[string]string{
			"Cookie": "admin_session=ok",
		})
		if scraped.StatusCode != http.StatusOK {
			t.Fatalf("GET /metrics status = %d, want 200", scraped.StatusCode)
		}
		return text
	}

	metricsBody := scrape()
	for _, line := range []string{
		`goatuin_requests_total{route="/api/cli/chat",outcome="success"} 1`,
		`goatuin_requests_total{route="/api/cli/chat",outcome="pre_stream_error"} 1`,
		`goatuin_llm_calls_total{model="canned-model-v1",provider="chat_completions"} 1`,
		`goatuin_llm_tokens_total{model="canned-model-v1",direction="input"} 7`,
		`goatuin_llm_tokens_total{model="canned-model-v1",direction="output"} 3`,
		`goatuin_turn_duration_seconds_count 1`,
		`goatuin_active_turns 0`,
		`goatuin_build_info{version="v-test",goos="linux",goarch="amd64"} 1`,
	} {
		if !strings.Contains(metricsBody, line) {
			t.Fatalf("metrics body missing %q:\n%s", line, metricsBody)
		}
	}

	// Cardinality stays bounded to the two route/outcome series.
	before := metricsRequestSeries(metricsBody)
	if len(before) != 2 {
		t.Fatalf("requests_total series = %v, want exactly 2", before)
	}
	for _, line := range before {
		if !strings.Contains(line, `route="/api/cli/chat"`) {
			t.Fatalf("unbounded route series %q", line)
		}
	}

	// An unknown route never reaches ServeChat and must not create a series.
	missing, _ := e2eDo(t, http.MethodGet, stack.server.URL+"/does-not-exist", "", nil)
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route status = %d, want 404", missing.StatusCode)
	}
	after := metricsRequestSeries(scrape())
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("unknown route changed requests_total series:\nbefore: %v\nafter:  %v", before, after)
	}
	for _, line := range after {
		if strings.Contains(line, "does-not-exist") || strings.Contains(line, "not_found") {
			t.Fatalf("unknown route created a series: %q", line)
		}
	}
}
