package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/observability"
)

var bodyLimitConfig = serverTestConfigWith("request_body_limit_mb = 1")

type unreadableBody struct {
	read bool
}

func (body *unreadableBody) Read([]byte) (int, error) {
	body.read = true
	return 0, io.ErrUnexpectedEOF
}

// TestOversizedContentLengthRejectedBeforeHandler pins the body cap: a
// declared length over the limit is 400 before the body is read and before the
// chat handler runs.
func TestOversizedContentLengthRejectedBeforeHandler(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, bodyLimitConfig))
	handlerCalled := false
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			handlerCalled = true
			writer.WriteHeader(http.StatusOK)
		})
	})

	body := &unreadableBody{}
	request := httptest.NewRequest(http.MethodPost, RouteChat, nil)
	request.Body = io.NopCloser(body)
	request.ContentLength = 1024*1024 + 1

	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if want := `{"error":"invalid_request","message":"Request body too large"}`; recorder.Body.String() != want {
		t.Fatalf("body = %q, want %q", recorder.Body.String(), want)
	}
	if body.read {
		t.Fatal("body was read despite a Content-Length over the limit")
	}
	if handlerCalled {
		t.Fatal("chat handler ran for an oversized body")
	}
}

// TestOversizedChunkedBodyRejected covers the unknown-length path: the decoder
// reads through http.MaxBytesReader and the cap still yields the 400 shape.
func TestOversizedChunkedBodyRejected(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, bodyLimitConfig))
	handlerCalled := false
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			handlerCalled = true
			writer.WriteHeader(http.StatusOK)
		})
	})

	payload := `"` + strings.Repeat("a", 1024*1024) + `"`
	request := httptest.NewRequest(http.MethodPost, RouteChat, strings.NewReader(payload))
	request.ContentLength = -1

	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %q)", recorder.Code, recorder.Body.String())
	}
	if want := `{"error":"invalid_request","message":"Request body too large"}`; recorder.Body.String() != want {
		t.Fatalf("body = %q, want %q", recorder.Body.String(), want)
	}
	if handlerCalled {
		t.Fatal("chat handler ran for an oversized chunked body")
	}
}

// TestRequestBodyCapturedForInspector is the M1 producer acceptance: the raw
// chat body lands on the request scope only when inspector.content is "full",
// strictly bounded to max_payload_bytes, while the JSON decode is unaffected.
func TestRequestBodyCapturedForInspector(t *testing.T) {
	small := `{"messages":[{"role":"user","content":"hi"}]}`
	large := `{"messages":[{"role":"user","content":"` + strings.Repeat("a", 500) + `"}]}`

	cases := []struct {
		name       string
		toml       string
		body       string
		wantLimit  int
		wantMarker bool
	}{
		{
			name:      "full keeps the complete body under the bound",
			toml:      serverTestConfig,
			body:      small,
			wantLimit: 4096,
		},
		{
			name:       "full truncates strictly at max_payload_bytes",
			toml:       serverTestConfigWith("[inspector]\ncontent = \"full\"\nmax_payload_bytes = 64\n"),
			body:       large,
			wantLimit:  64,
			wantMarker: true,
		},
		{
			name: "off captures nothing",
			toml: serverTestConfigWith("[inspector]\ncontent = \"off\"\n"),
			body: small,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			source := NewStaticSource(mustSnapshot(t, testCase.toml))
			var got *Scope
			server := newTestServer(t, source, nil, func(options *Options) {
				options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
					got = scope
					writer.WriteHeader(http.StatusOK)
				})
			})

			recorder := perform(server, http.MethodPost, RouteChat, testCase.body, nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %q)", recorder.Code, recorder.Body.String())
			}
			if got == nil {
				t.Fatal("chat handler did not receive a scope")
			}
			if got.Params == nil {
				t.Fatal("body capture broke the JSON decode: Params is nil")
			}
			if testCase.wantLimit == 0 {
				if got.RequestPayload != "" {
					t.Fatalf("RequestPayload = %q, want empty with content off", got.RequestPayload)
				}
				return
			}
			if len(got.RequestPayload) > testCase.wantLimit {
				t.Fatalf("RequestPayload length = %d, want <= %d", len(got.RequestPayload), testCase.wantLimit)
			}
			if testCase.wantMarker != strings.Contains(got.RequestPayload, "(truncated)") {
				t.Fatalf("RequestPayload = %q, wantMarker %v", got.RequestPayload, testCase.wantMarker)
			}
			if !testCase.wantMarker && got.RequestPayload != testCase.body {
				t.Fatalf("RequestPayload = %q, want the complete body %q", got.RequestPayload, testCase.body)
			}
			if !strings.HasPrefix(got.RequestPayload, `{"messages":`) {
				t.Fatalf("RequestPayload = %q, want the raw body prefix", got.RequestPayload)
			}
		})
	}
}

func TestMalformedJSONRejected(t *testing.T) {
	const wantBody = `{"error":"invalid_request","message":"Failed to decode request parameters: invalid JSON"}`

	source := NewStaticSource(mustSnapshot(t, serverTestConfig))

	for _, body := range []string{`{"messages":`, `not json`, `{} {}`} {
		t.Run(body, func(t *testing.T) {
			handlerCalled := false
			server := newTestServer(t, source, nil, func(options *Options) {
				options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
					handlerCalled = true
					writer.WriteHeader(http.StatusOK)
				})
			})

			recorder := perform(server, http.MethodPost, RouteChat, body, nil)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
			if recorder.Body.String() != wantBody {
				t.Fatalf("body = %q, want %q", recorder.Body.String(), wantBody)
			}
			if handlerCalled {
				t.Fatal("chat handler ran for malformed JSON")
			}
		})
	}
}

// TestAnyTopLevelJSONTypeAccepted proves the shell decodes JSON without
// imposing a shape; P1-05 owns the request-shape validation.
func TestAnyTopLevelJSONTypeAccepted(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))

	for _, body := range []string{`{}`, `[]`, `"hello"`, `123`, `null`} {
		t.Run(body, func(t *testing.T) {
			called := false
			server := newTestServer(t, source, nil, func(options *Options) {
				options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
					called = true
					writer.WriteHeader(http.StatusOK)
				})
			})

			recorder := perform(server, http.MethodPost, RouteChat, body, nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %q)", recorder.Code, recorder.Body.String())
			}
			if !called {
				t.Fatalf("chat handler did not run for top-level JSON %s", body)
			}
		})
	}
}

func TestPanicRecoveryBeforeWrite(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	logger, logs := mustLogger(t)
	server := newTestServer(t, source, logger, func(options *Options) {
		options.Chat = chatHandlerFunc(func(http.ResponseWriter, *http.Request, *Scope) {
			panic("boom")
		})
	})

	recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", recorder.Code)
	}
	if want := `{"error":"internal_error","message":"Internal server error"}`; recorder.Body.String() != want {
		t.Fatalf("body = %q, want %q", recorder.Body.String(), want)
	}
	if !strings.Contains(logs.String(), "request panicked") {
		t.Fatalf("log output = %q, want the panic recovery record", logs.String())
	}
}

func TestPanicAfterWriteDoesNotCorruptResponse(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte("event: text\ndata: partial\n\n"))
			panic("boom after write")
		})
	})

	recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (headers already sent)", recorder.Code)
	}
	const want = "event: text\ndata: partial\n\n"
	if body := recorder.Body.String(); body != want {
		t.Fatalf("body = %q, want exactly the partial response %q", body, want)
	}
}

// TestLoggingDoesNotLeakBodyOrAuthorization captures the slog output and
// asserts neither the bearer token nor request body bytes reach it.
func TestLoggingDoesNotLeakBodyOrAuthorization(t *testing.T) {
	const token = "log-secret-token"
	const bodySecret = "body-secret-marker"

	source := NewStaticSource(mustSnapshot(t, serverTestConfigWith(`auth_token = "`+token+`"`)))
	logger, logs := mustLogger(t)
	server := newTestServer(t, source, logger, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			writer.WriteHeader(http.StatusOK)
		})
	})

	body := `{"messages":[{"role":"user","content":"` + bodySecret + `"}]}`
	recorder := perform(server, http.MethodPost, RouteChat, body, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}

	output := logs.String()
	for _, leaked := range []string{token, bodySecret, "Authorization"} {
		if strings.Contains(output, leaked) {
			t.Fatalf("log output leaked %q: %s", leaked, output)
		}
	}
	for _, expected := range []string{"request started", "request finished"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("log output = %q, want %q", output, expected)
		}
	}
}

// TestRequestScopeLoggerCarriesFieldsOnce pins M1/L8 at the middleware seam:
// the scope carries the request-scoped logger, and the start/finish records do
// not repeat the route or request fields that WithRequest already adds.
func TestRequestScopeLoggerCarriesFieldsOnce(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	logger, logs := mustLogger(t)
	var got *Scope
	var handlerLogger *observability.Logger

	server := newTestServer(t, source, logger, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, request *http.Request, scope *Scope) {
			got = scope
			handlerLogger = scope.Logger
			if scope.Logger != nil {
				scope.Logger.Info("turn probe")
			}
			writer.WriteHeader(http.StatusOK)
		})
	})

	recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got == nil {
		t.Fatal("chat handler did not receive a scope")
	}
	if handlerLogger == nil {
		t.Fatal("scope.Logger is nil; the controller cannot join turn lines to the request")
	}

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("log lines = %d, want start, probe, finish:\n%s", len(lines), logs.String())
	}
	var sawStart, sawFinish, sawProbe bool
	for _, line := range lines {
		if strings.Count(line, "trace_id=") != 1 {
			t.Fatalf("trace_id keys = %d, want 1: %s", strings.Count(line, "trace_id="), line)
		}
		if strings.Count(line, "session_id=") != 1 {
			t.Fatalf("session_id keys = %d, want 1: %s", strings.Count(line, "session_id="), line)
		}
		if strings.Count(line, "route=") != 1 {
			t.Fatalf("route keys = %d, want 1: %s", strings.Count(line, "route="), line)
		}
		if !strings.Contains(line, "trace_id="+got.TraceID) {
			t.Fatalf("line does not carry the scope trace id %q: %s", got.TraceID, line)
		}
		switch {
		case strings.Contains(line, "request started"):
			sawStart = true
		case strings.Contains(line, "request finished"):
			sawFinish = true
		case strings.Contains(line, "turn probe"):
			sawProbe = true
		}
	}
	if !sawStart || !sawFinish || !sawProbe {
		t.Fatalf("missing records (start=%v probe=%v finish=%v):\n%s", sawStart, sawProbe, sawFinish, logs.String())
	}
}

// TestProbesAreNotLogged pins probePath at the middleware seam: container
// runtimes poll /healthz and /readyz continuously, so a start/finish pair per
// probe would bury real traffic in the log. Ordinary requests keep theirs.
func TestProbesAreNotLogged(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	logger, logs := mustLogger(t)
	server := newTestServer(t, source, logger, nil)

	for _, route := range []string{RouteHealthz, RouteReadyz} {
		if recorder := perform(server, http.MethodGet, route, "", nil); recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", route, recorder.Code)
		}
	}
	if output := logs.String(); output != "" {
		t.Fatalf("probe requests were logged:\n%s", output)
	}

	perform(server, http.MethodGet, "/not-a-route", "", nil)
	if output := logs.String(); !strings.Contains(output, "request started") {
		t.Fatalf("ordinary request was not logged:\n%s", output)
	}
}

func TestStatusWriterPreservesFlusher(t *testing.T) {
	tracking := newFlushTrackingWriter()
	wrapped, capture := newStatusWriter(tracking)

	flusher, ok := wrapped.(http.Flusher)
	if !ok {
		t.Fatal("wrapped writer does not implement http.Flusher")
	}
	flusher.Flush()
	if tracking.flushes != 1 {
		t.Fatalf("underlying flushes = %d, want 1", tracking.flushes)
	}
	if capture.Status() != http.StatusOK {
		t.Fatalf("captured status = %d, want 200 after flush", capture.Status())
	}

	second := newFlushTrackingWriter()
	secondWrapped, secondCapture := newStatusWriter(second)
	secondWrapped.WriteHeader(http.StatusNoContent)
	if secondCapture.Status() != http.StatusNoContent {
		t.Fatalf("captured status = %d, want 204", secondCapture.Status())
	}
	if second.status != http.StatusNoContent {
		t.Fatalf("underlying status = %d, want 204", second.status)
	}
}

func TestStatusWriterDoesNotInventFlusher(t *testing.T) {
	plain := &plainResponseWriter{header: make(http.Header)}
	wrapped, _ := newStatusWriter(plain)

	if _, ok := wrapped.(http.Flusher); ok {
		t.Fatal("wrapped writer invented http.Flusher for a plain ResponseWriter")
	}
	if _, err := wrapped.Write([]byte("data")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if plain.body.String() != "data" {
		t.Fatalf("underlying body = %q, want data", plain.body.String())
	}
}

type flushTrackingWriter struct {
	header  http.Header
	body    bytes.Buffer
	status  int
	flushes int
}

func newFlushTrackingWriter() *flushTrackingWriter {
	return &flushTrackingWriter{header: make(http.Header)}
}

func (writer *flushTrackingWriter) Header() http.Header {
	return writer.header
}

func (writer *flushTrackingWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	return writer.body.Write(data)
}

func (writer *flushTrackingWriter) WriteHeader(status int) {
	writer.status = status
}

func (writer *flushTrackingWriter) Flush() {
	writer.flushes++
}

type plainResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (writer *plainResponseWriter) Header() http.Header {
	return writer.header
}

func (writer *plainResponseWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	return writer.body.Write(data)
}

func (writer *plainResponseWriter) WriteHeader(status int) {
	writer.status = status
}
