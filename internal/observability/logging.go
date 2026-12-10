package observability

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
)

// Format selects the slog handler encoding.
type Format string

const (
	// FormatJSON emits one JSON object per record (the production default).
	FormatJSON Format = "json"
	// FormatText emits the standard slog text encoding (useful for a terminal).
	FormatText Format = "text"
)

// Request phases accepted by RequestFailed. They match the reference server's
// split between failures before the SSE stream starts and failures during it.
const (
	PhasePreStream  = "pre-stream"
	PhasePostStream = "post-stream"
)

// Config is the operator-facing [log] section plus the resolved secret values
// that must never appear in output.
//
// Secrets are the values behind api_key, auth_token, brave_api_key,
// firecrawl_api_key, and the P3-07 literal-credential heuristic hits. The
// caller resolves env/cmd references before constructing the logger, so the
// scrubber sees the actual strings an operator would otherwise leak.
type Config struct {
	// Level is one of debug, info, warn, error. Empty defaults to info.
	Level string
	// Format is json or text. Empty defaults to json.
	Format Format
	// Output receives records. Nil defaults to os.Stderr.
	Output io.Writer
	// Secrets are values to redact everywhere.
	Secrets []string
	// Scrubber optionally supplies the shared scrubber used by the logger,
	// inspector, dashboard, and config editor. When nil, New creates one from
	// Secrets. When non-nil, Secrets replace its secret set (nil clears it),
	// so a reload can keep the same instance pointed at the new configuration.
	Scrubber *Scrubber
}

// RequestFields is the request-scoped context carried by every record for one
// turn. It mirrors the TurnRecorder RequestEvent (blueprint 3.11) so the
// controller and driver populate one shape and the logger adds the fields.
//
// ClientVersion is the User-Agent-derived version token. InvocationID and
// ClientVersion are client-supplied and are single-line-escaped and capped
// before logging (DEV-5); the wire request keeps the original values.
type RequestFields struct {
	TraceID       string
	SessionID     string
	InvocationID  string
	ModelAlias    string
	ModelID       string
	Protocol      string
	Route         string
	ClientVersion string
}

// Logger is the small logging surface the controller and driver use. It wraps
// log/slog so callers do not import slog directly, and it applies the shared
// DEV-4 scrubber to every record, including debug records.
type Logger struct {
	slog     *slog.Logger
	scrubber *Scrubber
	// level is shared by the handler and every child logger, so a reload can
	// change verbosity live (D22) without rebuilding handlers. Format is
	// fixed at boot: changing JSON to text requires a restart.
	level *slog.LevelVar
}

// New builds a logger from the resolved [log] configuration. An invalid level
// or format is an operator-facing configuration error.
func New(cfg Config) (*Logger, error) {
	level, err := parseLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	format, err := parseFormat(cfg.Format)
	if err != nil {
		return nil, err
	}

	output := cfg.Output
	if output == nil {
		output = os.Stderr
	}

	scrubber := cfg.Scrubber
	if scrubber == nil {
		scrubber = NewScrubber(cfg.Secrets...)
	} else {
		scrubber.SetSecrets(cfg.Secrets)
	}

	levelVar := &slog.LevelVar{}
	levelVar.Set(level)
	options := &slog.HandlerOptions{
		Level:       levelVar,
		ReplaceAttr: scrubber.ReplaceAttr,
	}

	var inner slog.Handler
	if format == FormatText {
		inner = slog.NewTextHandler(output, options)
	} else {
		inner = slog.NewJSONHandler(output, options)
	}

	return &Logger{
		slog:     slog.New(&redactingHandler{inner: inner, scrubber: scrubber}),
		scrubber: scrubber,
		level:    levelVar,
	}, nil
}

// Slog returns the underlying logger for the rare integration that truly needs
// a *slog.Logger. Prefer the typed methods and Info/Debug/Warn/Error here.
func (l *Logger) Slog() *slog.Logger {
	if l == nil || l.slog == nil {
		return discardLogger
	}
	return l.slog
}

// SetLevel changes verbosity live (D22). The handler holds a shared
// slog.LevelVar, so every child logger derived from this one follows without a
// rebuild. Format is intentionally not switchable at runtime: JSON and text are
// different handlers and the choice is fixed at boot.
func (l *Logger) SetLevel(raw string) error {
	if l == nil || l.level == nil {
		return nil
	}
	level, err := parseLevel(raw)
	if err != nil {
		return err
	}
	l.level.Set(level)
	return nil
}

// Scrubber returns the shared scrubber. The dashboard, inspector, and config
// editor use the same instance (blueprint 3.13/DEV-4), so a reload updates the
// secret set for all of them at once.
func (l *Logger) Scrubber() *Scrubber {
	if l == nil {
		return nil
	}
	return l.scrubber
}

// With returns a child logger with extra structured fields. Values are passed
// through the scrubber by the handler, so a caller cannot bypass redaction by
// adding fields here.
func (l *Logger) With(args ...any) *Logger {
	if l == nil {
		return nil
	}
	return &Logger{slog: l.Slog().With(args...), scrubber: l.scrubber, level: l.level}
}

// WithRequest returns a child logger carrying the request-scoped fields. Every
// value is sanitized for log safety; the RequestFields value itself is not
// modified, so the controller can still send the original identifiers
// upstream.
func (l *Logger) WithRequest(fields RequestFields) *Logger {
	if l == nil {
		return nil
	}
	return l.With(
		slog.String("trace_id", SanitizeIdentifier(fields.TraceID)),
		slog.String("session_id", SanitizeIdentifier(fields.SessionID)),
		slog.String("invocation_id", SanitizeIdentifier(fields.InvocationID)),
		slog.String("model_alias", SanitizeIdentifier(fields.ModelAlias)),
		slog.String("model_id", SanitizeIdentifier(fields.ModelID)),
		slog.String("protocol", SanitizeIdentifier(fields.Protocol)),
		slog.String("route", SanitizeIdentifier(fields.Route)),
		slog.String("user_agent_version", SanitizeIdentifier(fields.ClientVersion)),
	)
}

// Debug logs at debug level. Debug records are still redacted; model content
// and request bodies must only ever be logged at this level (never at info).
func (l *Logger) Debug(msg string, args ...any) { l.Slog().Debug(msg, args...) }

// DebugEnabled reports whether debug records are emitted. Callers use it to
// avoid building request bodies or model content that would be discarded.
func (l *Logger) DebugEnabled() bool {
	return l.Slog().Enabled(context.Background(), slog.LevelDebug)
}

// Info logs at info level. Never pass request bodies or model content here;
// use Debug (which still redacts) for content.
func (l *Logger) Info(msg string, args ...any) { l.Slog().Info(msg, args...) }

// Warn logs at warning level. Like Info, it is not a place for request bodies
// or model content.
func (l *Logger) Warn(msg string, args ...any) { l.Slog().Warn(msg, args...) }

// Error logs at error level. Like Info, it is not a place for request bodies
// or model content.
func (l *Logger) Error(msg string, args ...any) { l.Slog().Error(msg, args...) }

// RequestStarted mirrors the server's request-start timing line. The route is
// already carried by WithRequest, so this method adds only the method to avoid
// a duplicate route key in the record.
func (l *Logger) RequestStarted(method string) {
	l.Slog().Info("[cli_chat] request started",
		"method", method,
	)
}

// RequestFinished mirrors the server's request-finish timing line.
func (l *Logger) RequestFinished(status int, duration time.Duration) {
	l.Slog().Info("[cli_chat] request finished",
		"status", status,
		"duration_ms", duration.Milliseconds(),
	)
}

// RequestFailed logs the reference's pre-stream/post-stream failure line. The
// provider detail stays in the log record: the controller must not put it in
// the SSE error message (blueprint 3.4).
func (l *Logger) RequestFailed(phase string, err error) {
	detail := "(none)"
	if err != nil {
		detail = SanitizeLine(err.Error())
	}
	l.Slog().Error(fmt.Sprintf("[cli_chat] request failed (%s): %s", SanitizeIdentifier(phase), detail))
}

// LlmCallStarted logs the start of one LLM call.
func (l *Logger) LlmCallStarted(iteration int, model string) {
	l.Slog().Info("[cli_chat] llm_call_started",
		"iteration", iteration,
		"model", model,
	)
}

// LlmFirstToken logs the first-token latency for one LLM call.
func (l *Logger) LlmFirstToken(iteration int, ttft time.Duration) {
	l.Slog().Info("[cli_chat] llm_first_token",
		"iteration", iteration,
		"ttft_ms", ttft.Milliseconds(),
	)
}

// LlmCallCompleted logs a completed LLM call. ttft is nil when no first token
// arrived before the stream resolved; tokens_per_second is then "(none)",
// mirroring the reference's optional rendering. Throughput is computed over
// the generation window (duration minus TTFT), not the whole call.
func (l *Logger) LlmCallCompleted(iteration int, duration time.Duration, ttft *time.Duration, outputTokens int) {
	args := []any{
		"iteration", iteration,
		"duration_ms", duration.Milliseconds(),
	}
	if ttft == nil {
		args = append(args,
			"ttft_ms", "(none)",
			"output_tokens", outputTokens,
			"tokens_per_second", "(none)",
		)
	} else {
		args = append(args, "ttft_ms", ttft.Milliseconds())
		generation := duration - *ttft
		if outputTokens > 0 && generation > 0 {
			tps := math.Round(float64(outputTokens)/generation.Seconds()*10) / 10
			args = append(args,
				"output_tokens", outputTokens,
				"tokens_per_second", tps,
			)
		} else {
			args = append(args,
				"output_tokens", outputTokens,
				"tokens_per_second", "(none)",
			)
		}
	}
	l.Slog().Info("[cli_chat] llm_call_completed", args...)
}

// LlmCallFailed logs a failed LLM call. The detail is operator-only and is
// single-line-escaped and scrubbed by the handler.
func (l *Logger) LlmCallFailed(iteration int, errorType, detail string, duration time.Duration) {
	if detail == "" {
		detail = "(none)"
	}
	l.Slog().Error("[cli_chat] llm_call_failed",
		"iteration", iteration,
		"error_type", errorType,
		"detail", detail,
		"duration_ms", duration.Milliseconds(),
	)
}

// ServerToolCompleted logs one completed server-side tool. Error results are
// warnings, matching the reference observer's level choice.
func (l *Logger) ServerToolCompleted(name string, duration time.Duration, isError bool) {
	args := []any{
		"name", name,
		"duration_ms", duration.Milliseconds(),
		"is_error", isError,
	}
	if isError {
		l.Slog().Warn("[cli_chat] server_tool_completed", args...)
		return
	}
	l.Slog().Info("[cli_chat] server_tool_completed", args...)
}

// TurnCompleted logs the terminal outcome of a turn, including its accrued
// usage. outcome is one of success, paused, failed, cancelled,
// credit_exhausted, or max_tool_iterations (blueprint 3.11).
func (l *Logger) TurnCompleted(outcome string, llmCalls int, duration time.Duration, accrued usage.Usage) {
	l.Slog().Info("[cli_chat] turn_completed",
		"outcome", outcome,
		"duration_ms", duration.Milliseconds(),
		"llm_calls", llmCalls,
		"input_tokens", accrued.InputTokens,
		"output_tokens", accrued.OutputTokens,
		"total_tokens", accrued.TotalTokens,
		"cached_tokens", accrued.CachedTokens,
		"cache_creation_tokens", accrued.CacheCreationTokens,
	)
}

// NoUsageData logs the loop's warning that the provider reported no usage.
func (l *Logger) NoUsageData() {
	l.Slog().Warn("no usage data in LLM response")
}

// redactingHandler scrubs the record message, which slog's ReplaceAttr hook
// cannot reach. Attribute values are scrubbed by the inner handler's
// ReplaceAttr.
type redactingHandler struct {
	inner    slog.Handler
	scrubber *Scrubber
}

func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *redactingHandler) Handle(ctx context.Context, record slog.Record) error {
	cloned := record.Clone()
	cloned.Message = SanitizeLine(h.scrubber.Redact(record.Message))
	return h.inner.Handle(ctx, cloned)
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &redactingHandler{inner: h.inner.WithAttrs(attrs), scrubber: h.scrubber}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{inner: h.inner.WithGroup(name), scrubber: h.scrubber}
}

func parseLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log level %q (want debug, info, warn, or error)", raw)
	}
}

func parseFormat(raw Format) (Format, error) {
	switch Format(strings.ToLower(strings.TrimSpace(string(raw)))) {
	case "":
		return FormatJSON, nil
	case FormatJSON:
		return FormatJSON, nil
	case FormatText:
		return FormatText, nil
	default:
		return "", fmt.Errorf("invalid log format %q (want json or text)", raw)
	}
}

var discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))
