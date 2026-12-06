package observability

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
)

func newTestLogger(t *testing.T, cfg Config) (*Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	cfg.Output = &buf
	logger, err := New(cfg)
	if err != nil {
		t.Fatalf("New(%+v): %v", cfg, err)
	}
	return logger, &buf
}

func jsonLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	raw := strings.TrimSpace(buf.String())
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func stringField(t *testing.T, record map[string]any, key string) string {
	t.Helper()
	value, ok := record[key]
	if !ok {
		t.Fatalf("missing field %q in record %v", key, record)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("field %q = %#v, want string", key, value)
	}
	return text
}

func numberField(t *testing.T, record map[string]any, key string) float64 {
	t.Helper()
	value, ok := record[key]
	if !ok {
		t.Fatalf("missing field %q in record %v", key, record)
	}
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("field %q = %#v, want number", key, value)
	}
	return number
}

func boolField(t *testing.T, record map[string]any, key string) bool {
	t.Helper()
	value, ok := record[key]
	if !ok {
		t.Fatalf("missing field %q in record %v", key, record)
	}
	boolean, ok := value.(bool)
	if !ok {
		t.Fatalf("field %q = %#v, want bool", key, value)
	}
	return boolean
}

func TestNewLoggerLevelsAndFormats(t *testing.T) {
	t.Run("defaults to info json", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{})
		logger.Debug("hidden")
		logger.Info("visible")

		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1 (debug suppressed at info)", len(records))
		}
		if got := stringField(t, records[0], "level"); got != "INFO" {
			t.Fatalf("level = %q, want INFO", got)
		}
		if got := stringField(t, records[0], "msg"); got != "visible" {
			t.Fatalf("msg = %q, want visible", got)
		}
	})

	t.Run("debug emits", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{Level: "debug"})
		logger.Debug("visible")

		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1", len(records))
		}
		if got := stringField(t, records[0], "level"); got != "DEBUG" {
			t.Fatalf("level = %q, want DEBUG", got)
		}
	})

	t.Run("warn suppresses info", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{Level: "warn"})
		logger.Info("hidden")
		logger.Warn("visible")

		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1", len(records))
		}
		if got := stringField(t, records[0], "level"); got != "WARN" {
			t.Fatalf("level = %q, want WARN", got)
		}
	})

	t.Run("error suppresses warn", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{Level: "error"})
		logger.Warn("hidden")
		logger.Error("visible")

		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1", len(records))
		}
		if got := stringField(t, records[0], "level"); got != "ERROR" {
			t.Fatalf("level = %q, want ERROR", got)
		}
	})

	t.Run("text format", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{Level: "debug", Format: FormatText})
		logger.Debug("hello", "answer", 42)

		raw := buf.String()
		for _, want := range []string{"level=DEBUG", "msg=hello", "answer=42"} {
			if !strings.Contains(raw, want) {
				t.Fatalf("text output %q does not contain %q", raw, want)
			}
		}
	})

	t.Run("invalid level", func(t *testing.T) {
		if _, err := New(Config{Level: "trace"}); err == nil {
			t.Fatal("New with level trace returned nil error")
		} else if !strings.Contains(err.Error(), "invalid log level") {
			t.Fatalf("error = %v, want an invalid log level message", err)
		}
	})

	t.Run("invalid format", func(t *testing.T) {
		if _, err := New(Config{Format: "yaml"}); err == nil {
			t.Fatal("New with format yaml returned nil error")
		} else if !strings.Contains(err.Error(), "invalid log format") {
			t.Fatalf("error = %v, want an invalid log format message", err)
		}
	})
}

func TestRequestScopedFields(t *testing.T) {
	logger, buf := newTestLogger(t, Config{})
	fields := RequestFields{
		TraceID:       "trace-1",
		SessionID:     "session-1",
		InvocationID:  "invocation-1",
		ModelAlias:    "default",
		ModelID:       "canned-model-v1",
		Protocol:      "chat_completions",
		Route:         "/api/cli/chat",
		ClientVersion: "18.24.8",
	}
	logger.WithRequest(fields).Info("probe")

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	record := records[0]

	want := map[string]string{
		"trace_id":           fields.TraceID,
		"session_id":         fields.SessionID,
		"invocation_id":      fields.InvocationID,
		"model_alias":        fields.ModelAlias,
		"model_id":           fields.ModelID,
		"protocol":           fields.Protocol,
		"route":              fields.Route,
		"user_agent_version": fields.ClientVersion,
	}
	for key, value := range want {
		if got := stringField(t, record, key); got != value {
			t.Fatalf("%s = %q, want %q", key, got, value)
		}
	}
}

// TestRequestStartedLogsRouteOnce pins L8: WithRequest already carries the
// route, so the start line must not add a second route key.
func TestRequestStartedLogsRouteOnce(t *testing.T) {
	logger, buf := newTestLogger(t, Config{})
	logger.WithRequest(RequestFields{TraceID: "trace-1", Route: "/api/cli/chat"}).RequestStarted("POST")

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if got := strings.Count(buf.String(), `"route"`); got != 1 {
		t.Fatalf("route keys = %d, want 1: %s", got, buf.String())
	}
	if got := stringField(t, records[0], "route"); got != "/api/cli/chat" {
		t.Fatalf("route = %q, want /api/cli/chat", got)
	}
	if got := stringField(t, records[0], "trace_id"); got != "trace-1" {
		t.Fatalf("trace_id = %q, want trace-1", got)
	}
}

func TestRequestScopedIdentifiersSanitized(t *testing.T) {
	logger, buf := newTestLogger(t, Config{})

	rawInvocation := "invocation\n\x1b[31m" + strings.Repeat("x", MaxIdentifierLength+20)
	rawClientVersion := "atuin/1.0\nforged-record"
	logger.WithRequest(RequestFields{
		InvocationID:  rawInvocation,
		ClientVersion: rawClientVersion,
	}).Info("probe")

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	gotInvocation := stringField(t, records[0], "invocation_id")
	if strings.ContainsAny(gotInvocation, "\n\r\x1b") {
		t.Fatalf("invocation_id = %q; log injection characters survived", gotInvocation)
	}
	if gotInvocation != SanitizeIdentifier(rawInvocation) {
		t.Fatalf("invocation_id = %q, want %q", gotInvocation, SanitizeIdentifier(rawInvocation))
	}
	if len([]rune(gotInvocation)) != MaxIdentifierLength {
		t.Fatalf("invocation_id length = %d, want %d", len([]rune(gotInvocation)), MaxIdentifierLength)
	}
	if got := stringField(t, records[0], "user_agent_version"); got != SanitizeIdentifier(rawClientVersion) {
		t.Fatalf("user_agent_version = %q, want %q", got, SanitizeIdentifier(rawClientVersion))
	}
	if got := strings.Count(buf.String(), "\n"); got != 1 {
		t.Fatalf("log output has %d newlines, want 1 (identifier must not forge a line)", got)
	}

	// The caller still holds the untouched identifier for the upstream request.
	if !strings.Contains(rawInvocation, "\n") || !strings.Contains(rawClientVersion, "\n") {
		t.Fatal("original client identifiers were mutated")
	}
}

func TestObserverMethods(t *testing.T) {
	logger, buf := newTestLogger(t, Config{Level: "debug"})

	ttft := 500 * time.Millisecond
	logger.WithRequest(RequestFields{Route: "/api/cli/chat"}).RequestStarted("POST")
	logger.RequestFinished(200, 1500*time.Millisecond)
	logger.LlmCallStarted(0, "canned-model-v1")
	logger.LlmFirstToken(0, 400*time.Millisecond)
	logger.LlmCallCompleted(0, 2*time.Second, &ttft, 30)
	logger.LlmCallCompleted(1, 2*time.Second, nil, 0)
	logger.LlmCallFailed(0, "llm_rate_limit", "HTTP 429 too many requests", time.Second)
	logger.ServerToolCompleted("web_search", 100*time.Millisecond, false)
	logger.ServerToolCompleted("web_scrape", 200*time.Millisecond, true)
	logger.TurnCompleted("success", 2, 3*time.Second, usage.Usage{
		InputTokens:         7,
		OutputTokens:        3,
		TotalTokens:         10,
		CachedTokens:        2,
		CacheCreationTokens: 1,
	})
	logger.NoUsageData()
	logger.RequestFailed(PhasePreStream, errors.New("decode failed"))
	logger.RequestFailed(PhasePostStream, errors.New("stream died"))

	records := jsonLines(t, buf)
	if len(records) != 13 {
		t.Fatalf("records = %d, want 13", len(records))
	}

	if got := stringField(t, records[0], "msg"); got != "[cli_chat] request started" {
		t.Fatalf("request started msg = %q", got)
	}
	if got := stringField(t, records[0], "method"); got != "POST" {
		t.Fatalf("method = %q", got)
	}
	if got := stringField(t, records[0], "route"); got != "/api/cli/chat" {
		t.Fatalf("route = %q", got)
	}
	if got := numberField(t, records[1], "duration_ms"); got != 1500 {
		t.Fatalf("request finished duration_ms = %v, want 1500", got)
	}

	if got := stringField(t, records[2], "msg"); got != "[cli_chat] llm_call_started" {
		t.Fatalf("llm_call_started msg = %q", got)
	}
	if got := stringField(t, records[2], "model"); got != "canned-model-v1" {
		t.Fatalf("llm_call_started model = %q", got)
	}
	if got := numberField(t, records[3], "ttft_ms"); got != 400 {
		t.Fatalf("llm_first_token ttft_ms = %v, want 400", got)
	}

	if got := numberField(t, records[4], "duration_ms"); got != 2000 {
		t.Fatalf("llm_call_completed duration_ms = %v, want 2000", got)
	}
	if got := numberField(t, records[4], "ttft_ms"); got != 500 {
		t.Fatalf("llm_call_completed ttft_ms = %v, want 500", got)
	}
	if got := numberField(t, records[4], "output_tokens"); got != 30 {
		t.Fatalf("llm_call_completed output_tokens = %v, want 30", got)
	}
	if got := numberField(t, records[4], "tokens_per_second"); got != 20 {
		t.Fatalf("llm_call_completed tokens_per_second = %v, want 20", got)
	}
	if got := stringField(t, records[5], "ttft_ms"); got != "(none)" {
		t.Fatalf("no-ttft ttft_ms = %q, want (none)", got)
	}
	if got := stringField(t, records[5], "tokens_per_second"); got != "(none)" {
		t.Fatalf("no-ttft tokens_per_second = %q, want (none)", got)
	}

	if got := stringField(t, records[6], "level"); got != "ERROR" {
		t.Fatalf("llm_call_failed level = %q, want ERROR", got)
	}
	if got := stringField(t, records[6], "error_type"); got != "llm_rate_limit" {
		t.Fatalf("llm_call_failed error_type = %q", got)
	}
	if got := stringField(t, records[6], "detail"); got != "HTTP 429 too many requests" {
		t.Fatalf("llm_call_failed detail = %q", got)
	}

	if got := stringField(t, records[7], "level"); got != "INFO" {
		t.Fatalf("successful tool level = %q, want INFO", got)
	}
	if got := boolField(t, records[7], "is_error"); got {
		t.Fatal("successful tool is_error = true, want false")
	}
	if got := stringField(t, records[8], "level"); got != "WARN" {
		t.Fatalf("failed tool level = %q, want WARN", got)
	}
	if got := boolField(t, records[8], "is_error"); !got {
		t.Fatal("failed tool is_error = false, want true")
	}

	if got := stringField(t, records[9], "outcome"); got != "success" {
		t.Fatalf("turn_completed outcome = %q", got)
	}
	if got := numberField(t, records[9], "llm_calls"); got != 2 {
		t.Fatalf("turn_completed llm_calls = %v, want 2", got)
	}
	if got := numberField(t, records[9], "input_tokens"); got != 7 {
		t.Fatalf("turn_completed input_tokens = %v, want 7", got)
	}
	if got := numberField(t, records[9], "cache_creation_tokens"); got != 1 {
		t.Fatalf("turn_completed cache_creation_tokens = %v, want 1", got)
	}

	if got := stringField(t, records[10], "level"); got != "WARN" {
		t.Fatalf("no usage warning level = %q, want WARN", got)
	}
	if got := stringField(t, records[10], "msg"); got != "no usage data in LLM response" {
		t.Fatalf("no usage warning msg = %q", got)
	}

	if got := stringField(t, records[11], "msg"); got != "[cli_chat] request failed (pre-stream): decode failed" {
		t.Fatalf("pre-stream failure msg = %q", got)
	}
	if got := stringField(t, records[12], "msg"); got != "[cli_chat] request failed (post-stream): stream died" {
		t.Fatalf("post-stream failure msg = %q", got)
	}
}

func TestRequestFailedRedactsDetail(t *testing.T) {
	logger, buf := newTestLogger(t, Config{Secrets: []string{"sk-config-secret"}})
	logger.RequestFailed(PhasePostStream, errors.New(
		"upstream: Authorization: Bearer sk-live-abcdef1234567890 sk-config-secret",
	))

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	message := stringField(t, records[0], "msg")
	if strings.Contains(message, "sk-live-abcdef1234567890") ||
		strings.Contains(message, "sk-config-secret") {
		t.Fatalf("failure message leaked a credential: %q", message)
	}
	if !strings.Contains(message, Redacted) {
		t.Fatalf("failure message = %q, want the redaction marker", message)
	}
}

func TestReplaceAttrRedactsHeaderFields(t *testing.T) {
	logger, buf := newTestLogger(t, Config{Secrets: []string{"configured-secret"}})
	logger.Info("headers",
		"authorization", "Bearer sk-live-abcdef1234567890",
		"Api-Key", "literal-api-key",
		"x-api-key", "literal-x-api-key",
		"X-Custom-Auth", "Bearer sk-live-abcdef1234567890",
		"Cookie", "session=abc",
		"X-Request-ID", "req-1",
		"X-Trace", "configured-secret",
	)

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	record := records[0]
	for _, key := range []string{"authorization", "Api-Key", "x-api-key", "X-Custom-Auth", "Cookie"} {
		if got := stringField(t, record, key); got != Redacted {
			t.Fatalf("%s = %q, want %q", key, got, Redacted)
		}
	}
	if got := stringField(t, record, "X-Request-ID"); got != "req-1" {
		t.Fatalf("X-Request-ID = %q, want req-1", got)
	}
	if got := stringField(t, record, "X-Trace"); got != Redacted {
		t.Fatalf("X-Trace = %q, want %q (configured secret)", got, Redacted)
	}
	if strings.Contains(buf.String(), "sk-live-abcdef1234567890") ||
		strings.Contains(buf.String(), "literal-api-key") ||
		strings.Contains(buf.String(), "literal-x-api-key") ||
		strings.Contains(buf.String(), "configured-secret") {
		t.Fatalf("output leaked a credential: %q", buf.String())
	}

	t.Run("with child", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{})
		logger.With("authorization", "Bearer sk-live-abcdef1234567890").Info("child")
		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1", len(records))
		}
		if got := stringField(t, records[0], "authorization"); got != Redacted {
			t.Fatalf("authorization = %q, want %q (WithAttrs path)", got, Redacted)
		}
	})

	t.Run("slog.Any string", func(t *testing.T) {
		logger, buf := newTestLogger(t, Config{Secrets: []string{"sk-any-secret"}})
		logger.Info("any",
			slog.Any("authorization", "literal-any-secret"),
			slog.Any("value", "sk-any-secret"),
			slog.Any("body", []byte("body sk-any-secret")),
			slog.Any("error", errors.New("boom sk-any-secret")),
		)
		records := jsonLines(t, buf)
		if len(records) != 1 {
			t.Fatalf("records = %d, want 1", len(records))
		}
		if got := stringField(t, records[0], "authorization"); got != Redacted {
			t.Fatalf("authorization = %q, want %q (slog.Any path)", got, Redacted)
		}
		if got := stringField(t, records[0], "value"); got != Redacted {
			t.Fatalf("value = %q, want %q (slog.Any path)", got, Redacted)
		}
		if got := stringField(t, records[0], "body"); got != "body "+Redacted {
			t.Fatalf("body = %q, want %q (slog.Any path)", got, "body "+Redacted)
		}
		if got := stringField(t, records[0], "error"); got != "boom "+Redacted {
			t.Fatalf("error = %q, want %q", got, "boom "+Redacted)
		}
		if strings.Contains(buf.String(), "literal-any-secret") || strings.Contains(buf.String(), "sk-any-secret") {
			t.Fatalf("slog.Any output leaked a credential: %q", buf.String())
		}
	})
}

func TestDebugStillRedacted(t *testing.T) {
	logger, buf := newTestLogger(t, Config{
		Level:   "debug",
		Secrets: []string{"sk-debug-secret"},
	})
	logger.Debug("request body sk-debug-secret",
		"authorization", "Bearer sk-live-abcdef1234567890",
		"url", "https://api.example/v1?token=query-token-value",
	)

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	raw := buf.String()
	for _, secret := range []string{"sk-debug-secret", "sk-live-abcdef1234567890", "query-token-value"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("debug record leaked %q: %s", secret, raw)
		}
	}
	if !strings.Contains(raw, Redacted) {
		t.Fatalf("debug record = %q, want the redaction marker", raw)
	}
}

func TestNoSecretInFormattedOutput(t *testing.T) {
	for _, format := range []Format{FormatJSON, FormatText} {
		t.Run(string(format), func(t *testing.T) {
			logger, buf := newTestLogger(t, Config{
				Level:   "debug",
				Format:  format,
				Secrets: []string{"sk-config-secret"},
			})
			logger.Info("msg with sk-config-secret")
			logger.Info("attrs",
				"authorization", "Bearer sk-live-abcdef1234567890",
				"url", "https://api.example/v1?key=query-key-value&ok=1",
			)
			logger.Debug("body", "body", "line1\nline2 sk-config-secret")

			raw := buf.String()
			for _, secret := range []string{
				"sk-config-secret",
				"sk-live-abcdef1234567890",
				"query-key-value",
			} {
				if strings.Contains(raw, secret) {
					t.Fatalf("output leaked %q: %s", secret, raw)
				}
			}
			if !strings.Contains(raw, Redacted) {
				t.Fatalf("output = %q, want the redaction marker", raw)
			}
			if got := strings.Count(raw, "\n"); got != 3 {
				t.Fatalf("output has %d newlines, want 3 (one per record; no forged lines)", got)
			}
		})
	}
}

func TestContentAtDebugSuppressedAtInfo(t *testing.T) {
	logger, buf := newTestLogger(t, Config{Level: "info"})
	if logger.DebugEnabled() {
		t.Fatal("DebugEnabled() = true for an info logger")
	}
	logger.Debug("request body", "body", "model content")
	if buf.Len() != 0 {
		t.Fatalf("info logger emitted a debug body: %q", buf.String())
	}

	logger, buf = newTestLogger(t, Config{Level: "debug", Secrets: []string{"secret-body-value"}})
	if !logger.DebugEnabled() {
		t.Fatal("DebugEnabled() = false for a debug logger")
	}
	logger.Debug("request body", "body", "model content secret-body-value")
	raw := buf.String()
	if strings.Contains(raw, "secret-body-value") {
		t.Fatalf("debug content leaked a secret: %q", raw)
	}
	if !strings.Contains(raw, Redacted) {
		t.Fatalf("debug content = %q, want the redaction marker", raw)
	}
}

func TestLoggerSharesScrubber(t *testing.T) {
	logger, buf := newTestLogger(t, Config{})
	child := logger.WithRequest(RequestFields{SessionID: "session-1"})
	if child.Scrubber() != logger.Scrubber() {
		t.Fatal("child logger does not share the parent scrubber")
	}

	logger.Scrubber().SetSecrets([]string{"rotated-secret"})
	child.Info("rotated", "value", "rotated-secret")

	records := jsonLines(t, buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if got := stringField(t, records[0], "value"); got != Redacted {
		t.Fatalf("value = %q, want %q; reloaded secret not scrubbed", got, Redacted)
	}
}

func TestNewReusesSharedScrubber(t *testing.T) {
	shared := NewScrubber("old-secret")
	var buf bytes.Buffer
	logger, err := New(Config{
		Output:   &buf,
		Scrubber: shared,
		Secrets:  []string{"rotated-secret"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if logger.Scrubber() != shared {
		t.Fatal("New did not reuse the supplied scrubber")
	}
	if got := shared.Redact("old-secret"); !strings.Contains(got, "old-secret") {
		t.Fatalf("SetSecrets should replace the shared set, got %q", got)
	}
	logger.Info("reload", "value", "rotated-secret")

	records := jsonLines(t, &buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if got := stringField(t, records[0], "value"); got != Redacted {
		t.Fatalf("value = %q, want %q", got, Redacted)
	}
	if strings.Contains(buf.String(), "rotated-secret") {
		t.Fatalf("output leaked the reloaded secret: %q", buf.String())
	}
}

func TestNilLoggerIsSafe(t *testing.T) {
	var logger *Logger
	if logger.Slog() == nil {
		t.Fatal("nil Logger.Slog() returned nil")
	}
	if logger.Scrubber() != nil {
		t.Fatal("nil Logger.Scrubber() should be nil")
	}
	if child := logger.WithRequest(RequestFields{}); child != nil {
		t.Fatalf("nil Logger.WithRequest() = %#v, want nil", child)
	}
	logger.Info("no panic")
	logger.RequestStarted("GET")
}
