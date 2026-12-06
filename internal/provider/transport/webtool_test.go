package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/webtools"
)

type webToolRoundTripper struct {
	base  http.RoundTripper
	calls int32
}

func (r *webToolRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	atomic.AddInt32(&r.calls, 1)
	return r.base.RoundTrip(request)
}

// The adapter forwards the method, body, ordered headers, and query string
// verbatim, and preserves a non-2xx status as an ordinary response. The
// injected client skips the production host allowlist (test-only trust), so
// loopback tests dial through it.
func TestNewWebToolsTransportForwardsRequestAndStatus(t *testing.T) {
	var (
		gotMethod string
		gotBody   string
		gotAuth   string
		gotQuery  string
	)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotMethod = request.Method
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		gotBody = string(body)
		gotAuth = request.Header.Get("Authorization")
		gotQuery = request.URL.RawQuery
		writer.WriteHeader(http.StatusTeapot)
		_, _ = writer.Write([]byte("short and stout"))
	}))
	defer server.Close()

	response, err := NewWebToolsTransport(&http.Client{})(context.Background(), webtools.HTTPRequest{
		Method: webtools.Post,
		URL:    server.URL + "/v1/scrape?q=a%20b",
		Headers: []webtools.Header{
			{Name: "Authorization", Value: "Bearer firecrawl-key"},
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
		t.Errorf("body = %q", gotBody)
	}
	if gotAuth != "Bearer firecrawl-key" {
		t.Errorf("authorization = %q", gotAuth)
	}
	if gotQuery != "q=a%20b" {
		t.Errorf("raw query = %q, want q=a%%20b", gotQuery)
	}
	if response.Status != http.StatusTeapot || response.Body != "short and stout" {
		t.Errorf("response = %#v, want 418/body", response)
	}
}

// The request's own timeout is the additional bound the executors set (10s
// Brave / 35s Firecrawl); a slow fake server must trip it.
func TestNewWebToolsTransportAppliesRequestTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = writer.Write([]byte("late"))
	}))
	defer server.Close()

	_, err := NewWebToolsTransport(&http.Client{})(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     server.URL,
		Timeout: 20 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("transport error = nil, want a timeout")
	}
}

// An injected client is used as-is (apart from the forced redirect policy), so
// tests and the composition root can supply their own transport.
func TestNewWebToolsTransportUsesInjectedClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("ok"))
	}))
	defer server.Close()

	roundTripper := &webToolRoundTripper{base: http.DefaultTransport}
	response, err := NewWebToolsTransport(&http.Client{Transport: roundTripper})(context.Background(), webtools.HTTPRequest{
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
	if response.Body != "ok" {
		t.Fatalf("body = %q, want ok", response.Body)
	}
}

// A redirect must never retarget a fixed web-tool host: the 3xx is returned
// as-is and Location is not fetched.
func TestNewWebToolsTransportDoesNotFollowRedirects(t *testing.T) {
	var secondHits int32
	second := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&secondHits, 1)
		_, _ = writer.Write([]byte("second"))
	}))
	defer second.Close()

	first := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, second.URL, http.StatusFound)
	}))
	defer first.Close()

	response, err := NewWebToolsTransport(&http.Client{})(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     first.URL,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("transport error = %v", err)
	}
	if response.Status != http.StatusFound {
		t.Fatalf("status = %d, want 302 returned to the caller", response.Status)
	}
	if got := atomic.LoadInt32(&secondHits); got != 0 {
		t.Fatalf("redirect target hits = %d, want 0", got)
	}
}

// The production (nil-client) path asserts the dialed host is exactly one of
// the two fixed web-tool API hosts (loopback literals exempt for httptest
// servers) before dialing; any other host is refused with no outbound request.
func TestNewWebToolsTransportProductionClientEnforcesHostAllowlist(t *testing.T) {
	for _, target := range []string{
		"https://example.com/v1/search",
		"https://api.search.brave.com.evil.example/v1/search",
		"https://firecrawl.dev/v1/scrape",
		"http://93.184.216.34/v1/scrape",
		"https://evil.example/v1/search",
	} {
		_, err := NewWebToolsTransport(nil)(context.Background(), webtools.HTTPRequest{
			Method:  webtools.Get,
			URL:     target,
			Timeout: time.Second,
		})
		if err == nil || !strings.Contains(err.Error(), "allowlist") {
			t.Errorf("URL %q: error = %v, want an allowlist refusal", target, err)
		}
	}
}

// The allowlist predicate accepts exactly the two fixed API hosts,
// case-insensitively, plus loopback literals (httptest production-path
// coverage, DEV-2-consistent), and rejects subdomains, bare domains,
// non-loopback IPs, and non-literal hostnames.
func TestIsAllowedWebToolHost(t *testing.T) {
	allowed := []string{"api.search.brave.com", "api.firecrawl.dev", "API.FIRECRAWL.DEV", "127.0.0.1", "::1"}
	for _, host := range allowed {
		if !isAllowedWebToolHost(host) {
			t.Errorf("host %q: not allowed, want allowed", host)
		}
	}
	denied := []string{"", "example.com", "api.search.brave.com.evil.example", "firecrawl.dev", "localhost", "93.184.216.34", "169.254.169.254"}
	for _, host := range denied {
		if isAllowedWebToolHost(host) {
			t.Errorf("host %q: allowed, want denied", host)
		}
	}
}
