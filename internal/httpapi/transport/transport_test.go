package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/webtools"
)

func TestHTTPTransportPreservesStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = writer.Write([]byte("too many"))
	}))
	defer server.Close()

	response, err := New()(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if response.Status != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", response.Status)
	}
	if response.Body != "too many" {
		t.Fatalf("body = %q, want too many", response.Body)
	}
}

func TestHTTPTransportAppliesTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = writer.Write([]byte("late"))
	}))
	defer server.Close()

	_, err := New()(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: 20 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("transport error = nil, want timeout")
	}
}

// The seam carries the caller's context so P1-06 can cancel an in-flight tool
// call on client disconnect; the request's own timeout must not detach it.
func TestHTTPTransportHonorsCallerCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = writer.Write([]byte("late"))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := New()(ctx, webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: time.Second,
	})
	if err == nil {
		t.Fatal("transport error = nil, want context canceled")
	}
}

// The web_scrape executor uses POST with a body and ordered headers; the
// production transport must forward all three verbatim (the executor tests use
// an injected transport, so this is the only coverage of that path).
func TestHTTPTransportPostsBodyAndHeaders(t *testing.T) {
	var (
		gotMethod string
		gotBody   string
		gotAuth   string
		gotCustom string
	)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotMethod = request.Method
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		gotBody = string(body)
		gotAuth = request.Header.Get("Authorization")
		gotCustom = request.Header.Get("X-Custom")
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte("created"))
	}))
	defer server.Close()

	response, err := New()(context.Background(), webtools.HTTPRequest{
		Method: webtools.Post,
		URL:    server.URL + "/v1/scrape",
		Headers: []webtools.Header{
			{Name: "Authorization", Value: "Bearer firecrawl-key"},
			{Name: "X-Custom", Value: "trace-1"},
		},
		Body:    `{"url":"https://example.com"}`,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotBody != `{"url":"https://example.com"}` {
		t.Errorf("body = %q, want the request body verbatim", gotBody)
	}
	if gotAuth != "Bearer firecrawl-key" {
		t.Errorf("authorization = %q", gotAuth)
	}
	if gotCustom != "trace-1" {
		t.Errorf("x-custom = %q", gotCustom)
	}
	if response.Status != http.StatusCreated {
		t.Errorf("status = %d, want 201", response.Status)
	}
	if response.Body != "created" {
		t.Errorf("body = %q, want created", response.Body)
	}
}

// A nil context is accepted and treated as context.Background; P1-06 always
// passes a real request context, but the fallback is part of the seam.
func TestHTTPTransportAcceptsNilContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("ok"))
	}))
	defer server.Close()

	response, err := New()(nil, webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if response.Status != http.StatusOK || response.Body != "ok" {
		t.Fatalf("response = %#v, want 200 ok", response)
	}
}

type countingRoundTripper struct {
	base  http.RoundTripper
	calls int32
}

func (r *countingRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	atomic.AddInt32(&r.calls, 1)
	return r.base.RoundTrip(request)
}

// NewWithClient uses the supplied client (P2-03 injectability), while New
// keeps the guarded default.
func TestHTTPTransportUsesInjectedClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("ok"))
	}))
	defer server.Close()

	roundTripper := &countingRoundTripper{base: http.DefaultTransport}
	response, err := NewWithClient(&http.Client{Transport: roundTripper})(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if got := atomic.LoadInt32(&roundTripper.calls); got != 1 {
		t.Fatalf("injected client calls = %d, want 1", got)
	}
	if response.Status != http.StatusOK || response.Body != "ok" {
		t.Fatalf("response = %#v, want 200 ok", response)
	}
}

// A 3xx from a web-tool API host is returned, never followed.
func TestHTTPTransportDoesNotFollowRedirects(t *testing.T) {
	var targetHits int32
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		_, _ = writer.Write([]byte("target"))
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL, http.StatusMovedPermanently)
	}))
	defer origin.Close()

	response, err := New()(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     origin.URL,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if response.Status != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", response.Status)
	}
	if got := atomic.LoadInt32(&targetHits); got != 0 {
		t.Fatalf("redirect target hits = %d, want 0", got)
	}
}
