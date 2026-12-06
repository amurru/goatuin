package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/protocol/uuid"
)

// Scope is the per-request view every CLI handler receives. It is computed
// exactly once at admission and carries the immutable generation snapshot, so
// a mid-request reload can never change what an in-flight turn sees (3.10).
// Chat handlers read the decoded JSON body from Params; shape validation
// belongs to the controller (P1-05), which is why Params has type any.
type Scope struct {
	// Snapshot is the captured config and instance generation.
	Snapshot

	// TraceID is the UUIDv7 request identifier used in logs and the inspector.
	TraceID string
	// AppVersion is the Atuin CLI version parsed from the User-Agent, or nil
	// when the header did not carry one.
	AppVersion *string
	// CurrentDate is the turn-context date, formatted once per request in UTC.
	CurrentDate string
	// StartedAt is the injected clock reading taken at admission.
	StartedAt time.Time
	// Params is the decoded JSON request body for the chat route. It may hold
	// any top-level JSON type; P1-05 rejects non-object shapes.
	Params any
	// Logger is the request-scoped logger. It carries trace_id, route, and the
	// User-Agent version; the controller derives a per-turn child with the
	// resolved session and model fields before handing the turn to the driver.
	Logger *observability.Logger
}

// scopeContextKey keeps the request scope private to this package's context.
type scopeContextKey struct{}

// ScopeFromContext returns the request scope installed by the server shell.
func ScopeFromContext(ctx context.Context) (*Scope, bool) {
	scope, ok := ctx.Value(scopeContextKey{}).(*Scope)
	return scope, ok
}

func newScope(source SnapshotSource, started time.Time, request *http.Request) *Scope {
	return &Scope{
		Snapshot:    source.Current(),
		TraceID:     uuid.Generate(),
		AppVersion:  ClientVersion(request.UserAgent()),
		CurrentDate: prompt.FormatDate(started),
		StartedAt:   started,
	}
}

// statusWriter records the response status while forwarding the original
// ResponseWriter. It is the recovery middleware's signal for whether headers
// have already been sent.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (writer *statusWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *statusWriter) WriteHeader(status int) {
	if writer.status != 0 {
		return
	}
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *statusWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(data)
}

// Status reports the status actually sent, defaulting to 200 once the handler
// returns without writing a header (net/http's implicit behavior).
func (writer *statusWriter) Status() int {
	if writer.status == 0 {
		return http.StatusOK
	}
	return writer.status
}

func (writer *statusWriter) written() bool {
	return writer.status != 0
}

// flushWriter adds http.Flusher to statusWriter only when the underlying
// writer supports it. SSE handlers type-assert on http.Flusher, so wrapping
// must not invent the capability for writers that never had it.
type flushWriter struct {
	*statusWriter
}

func (writer *flushWriter) Flush() {
	if !writer.written() {
		writer.WriteHeader(http.StatusOK)
	}
	if flusher, ok := writer.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func newStatusWriter(writer http.ResponseWriter) (http.ResponseWriter, *statusWriter) {
	capture := &statusWriter{ResponseWriter: writer}
	if _, ok := writer.(http.Flusher); ok {
		return &flushWriter{statusWriter: capture}, capture
	}
	return capture, capture
}

// requestMiddleware owns the per-request scope, timing, logging, status
// capture, and panic recovery. Recovery happens here so a panic in any later
// middleware or handler logs at error level and, when no header has escaped,
// still renders the fixed 500 JSON body. Once a handler has written, recovery
// writes nothing: corrupting a partial SSE stream or JSON body is worse than a
// truncated response.
func requestMiddleware(next http.Handler, source SnapshotSource, logger *observability.Logger, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captureWriter, capture := newStatusWriter(writer)
		started := now()
		route := routeLabel(request)
		active := logger

		defer func() {
			if recovered := recover(); recovered != nil {
				// The panic value is deliberately not logged: it can carry
				// request data. The trace id and route in the request logger
				// are enough to locate the failure.
				active.Error("[cli_chat] request panicked")
				if !capture.written() {
					writeJSONError(captureWriter, http.StatusInternalServerError, "internal_error", "Internal server error")
				}
			}
			active.RequestFinished(capture.Status(), now().Sub(started))
		}()

		scope := newScope(source, started, request)
		active = logger.WithRequest(observability.RequestFields{
			TraceID:       scope.TraceID,
			Route:         route,
			ClientVersion: clientVersionValue(scope.AppVersion),
		})
		scope.Logger = active
		active.RequestStarted(request.Method)

		ctx := context.WithValue(request.Context(), scopeContextKey{}, scope)
		next.ServeHTTP(captureWriter, request.WithContext(ctx))
	})
}

func clientVersionValue(version *string) string {
	if version == nil {
		return ""
	}
	return *version
}

// decodeRequestBody enforces the CLI body cap and decodes the chat parameters
// into the request scope. The Content-Length is checked before any read; a
// chunked or lying body is capped by http.MaxBytesReader while the decoder
// reads. Oversized bodies and malformed JSON both map to 400 invalid_request.
func decodeRequestBody(writer http.ResponseWriter, request *http.Request, limit int64, scope *Scope) bool {
	if request.ContentLength > limit {
		writeJSONError(writer, http.StatusBadRequest, "invalid_request", "Request body too large")
		return false
	}

	body := http.MaxBytesReader(writer, request.Body, limit)
	defer func() {
		_ = body.Close()
	}()

	decoder := json.NewDecoder(body)
	decoder.UseNumber()

	var params any
	if err := decoder.Decode(&params); err != nil {
		if isBodyTooLarge(err) {
			writeJSONError(writer, http.StatusBadRequest, "invalid_request", "Request body too large")
			return false
		}
		writeJSONError(writer, http.StatusBadRequest, "invalid_request", "Failed to decode request parameters: invalid JSON")
		return false
	}

	// A JSON document followed by another value or trailing garbage is not a
	// valid request body either.
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if isBodyTooLarge(err) {
			writeJSONError(writer, http.StatusBadRequest, "invalid_request", "Request body too large")
			return false
		}
		writeJSONError(writer, http.StatusBadRequest, "invalid_request", "Failed to decode request parameters: invalid JSON")
		return false
	}

	scope.Params = params
	return true
}

func isBodyTooLarge(err error) bool {
	var maxBytesError *http.MaxBytesError
	return errors.As(err, &maxBytesError)
}
