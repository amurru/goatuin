package webtools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const braveBody = `{"web":{"results":[{"title":"Gleam","url":"https://gleam.run","description":"A language"}]}}`

func testEnv(transport Transport) Env {
	return Env{
		BraveAPIKey:     "brave-key",
		FirecrawlAPIKey: "firecrawl-key",
		Transport:       transport,
	}
}

func noRequest(t *testing.T) Transport {
	t.Helper()
	return func(context.Context, HTTPRequest) (Response, error) {
		t.Fatal("transport called when no request was expected")
		return Response{}, nil
	}
}

func TestWebSearchBuildsRequestAndShapesResults(t *testing.T) {
	var captured HTTPRequest
	env := testEnv(func(_ context.Context, request HTTPRequest) (Response, error) {
		captured = request
		return Response{Status: 200, Body: braveBody}, nil
	})

	text, err := Search(context.Background(), env, map[string]any{"query": "gleam actors"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}

	if captured.Method != Get {
		t.Fatalf("method = %v, want Get", captured.Method)
	}
	wantURL := "https://api.search.brave.com/res/v1/web/search?q=gleam%20actors&count=5&search_lang=en"
	if captured.URL != wantURL {
		t.Fatalf("url = %q, want %q", captured.URL, wantURL)
	}
	wantHeaders := []Header{
		{Name: "X-Subscription-Token", Value: "brave-key"},
		{Name: "Accept", Value: "application/json"},
	}
	if !equalHeaders(captured.Headers, wantHeaders) {
		t.Fatalf("headers = %#v, want %#v", captured.Headers, wantHeaders)
	}
	if captured.Timeout != 10*time.Second {
		t.Fatalf("timeout = %v, want 10s", captured.Timeout)
	}
	if !strings.Contains(text, "<title>Gleam</title>") {
		t.Fatalf("text missing title: %q", text)
	}
	if !strings.Contains(text, "<url>https://gleam.run</url>") {
		t.Fatalf("text missing url: %q", text)
	}
}

func TestWebSearchEncodesQueryCharacters(t *testing.T) {
	var captured HTTPRequest
	env := testEnv(func(_ context.Context, request HTTPRequest) (Response, error) {
		captured = request
		return Response{Status: 200, Body: braveBody}, nil
	})

	if _, err := Search(context.Background(), env, map[string]any{"query": "a&b=c d"}); err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if !strings.Contains(captured.URL, "q=a%26b%3Dc%20d") {
		t.Fatalf("url = %q, want percent-encoded query", captured.URL)
	}

	if _, err := Search(context.Background(), env, map[string]any{"query": "!$'()*+-._~%"}); err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if !strings.Contains(captured.URL, "q=!$'()*+-._~%25") {
		t.Fatalf("url = %q, want Gleam unreserved set preserved", captured.URL)
	}
}

func TestWebSearchRequiresQuery(t *testing.T) {
	_, err := Search(context.Background(), testEnv(noRequest(t)), map[string]any{})
	if err == nil || err.Error() != "web_search requires 'query' parameter" {
		t.Fatalf("err = %v, want web_search requires 'query' parameter", err)
	}
}

func TestWebSearchRequiresConfiguredKey(t *testing.T) {
	env := testEnv(noRequest(t))
	env.BraveAPIKey = ""
	_, err := Search(context.Background(), env, map[string]any{"query": "gleam"})
	if err == nil || err.Error() != "Brave API key not configured" {
		t.Fatalf("err = %v, want Brave API key not configured", err)
	}
}

func TestWebSearchMapsStatusesToErrors(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{429, "Rate limit exceeded"},
		{500, "Search failed: HTTP 500"},
		{403, "Search failed: HTTP 403"},
	}
	for _, testCase := range cases {
		env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
			return Response{Status: testCase.status, Body: "irrelevant"}, nil
		})
		_, err := Search(context.Background(), env, map[string]any{"query": "gleam"})
		if err == nil || err.Error() != testCase.want {
			t.Fatalf("status %d err = %v, want %q", testCase.status, err, testCase.want)
		}
	}
}

func TestWebSearchTransportError(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{}, errors.New("timeout")
	})
	_, err := Search(context.Background(), env, map[string]any{"query": "gleam"})
	if err == nil || err.Error() != "Search failed: timeout" {
		t.Fatalf("err = %v, want Search failed: timeout", err)
	}
}

func TestWebSearchInvalidJSON(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: "<html>not json</html>"}, nil
	})
	_, err := Search(context.Background(), env, map[string]any{"query": "gleam"})
	if err == nil || err.Error() != "Search failed: invalid JSON response" {
		t.Fatalf("err = %v, want Search failed: invalid JSON response", err)
	}
}

func TestWebSearchUnexpectedShape(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `{"unexpected":true}`}, nil
	})
	_, err := Search(context.Background(), env, map[string]any{"query": "gleam"})
	if err == nil || err.Error() != "Search failed: unexpected response format" {
		t.Fatalf("err = %v, want Search failed: unexpected response format", err)
	}
}

func TestWebScrapeBuildsRequestAndShapesMarkdown(t *testing.T) {
	var captured HTTPRequest
	env := testEnv(func(_ context.Context, request HTTPRequest) (Response, error) {
		captured = request
		return Response{Status: 200, Body: `{"data":{"markdown":"# Example Content"}}`}, nil
	})

	text, err := Scrape(context.Background(), env, map[string]any{"url": "https://example.com"})
	if err != nil {
		t.Fatalf("Scrape() error = %v", err)
	}

	if captured.Method != Post {
		t.Fatalf("method = %v, want Post", captured.Method)
	}
	if captured.URL != "https://api.firecrawl.dev/v1/scrape" {
		t.Fatalf("url = %q", captured.URL)
	}
	wantHeaders := []Header{
		{Name: "Authorization", Value: "Bearer firecrawl-key"},
		{Name: "Content-Type", Value: "application/json"},
	}
	if !equalHeaders(captured.Headers, wantHeaders) {
		t.Fatalf("headers = %#v, want %#v", captured.Headers, wantHeaders)
	}
	wantBody := `{"url":"https://example.com","formats":["markdown"],"onlyMainContent":true,"timeout":30000}`
	if captured.Body != wantBody {
		t.Fatalf("body = %q, want %q", captured.Body, wantBody)
	}
	if captured.Timeout != 35*time.Second {
		t.Fatalf("timeout = %v, want 35s", captured.Timeout)
	}
	if !strings.Contains(text, "# Example Content") {
		t.Fatalf("text missing markdown: %q", text)
	}
}

func TestWebScrapeRequiresURL(t *testing.T) {
	_, err := Scrape(context.Background(), testEnv(noRequest(t)), map[string]any{})
	if err == nil || err.Error() != "web_scrape requires 'url' parameter" {
		t.Fatalf("err = %v, want web_scrape requires 'url' parameter", err)
	}
}

func TestWebScrapeRequiresConfiguredKey(t *testing.T) {
	env := testEnv(noRequest(t))
	env.FirecrawlAPIKey = ""
	_, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"})
	if err == nil || err.Error() != "Firecrawl API key not configured" {
		t.Fatalf("err = %v, want Firecrawl API key not configured", err)
	}
}

func TestWebScrapeMapsStatusesToErrors(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{402, "Payment required for scraping service"},
		{429, "Rate limit exceeded"},
		{500, "Scrape failed: HTTP 500"},
	}
	for _, testCase := range cases {
		env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
			return Response{Status: testCase.status, Body: "irrelevant"}, nil
		})
		_, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"})
		if err == nil || err.Error() != testCase.want {
			t.Fatalf("status %d err = %v, want %q", testCase.status, err, testCase.want)
		}
	}
}

func TestWebScrapeMissingMarkdown(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `{"data":{"html":"<p>hi</p>"}}`}, nil
	})
	_, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"})
	if err == nil || err.Error() != "Scrape failed: no markdown content returned" {
		t.Fatalf("err = %v, want Scrape failed: no markdown content returned", err)
	}
}

func TestWebScrapeInvalidJSON(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: "<html>not json</html>"}, nil
	})
	_, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"})
	if err == nil || err.Error() != "Scrape failed: invalid JSON response" {
		t.Fatalf("err = %v, want Scrape failed: invalid JSON response", err)
	}
}

func TestWebScrapeUnexpectedShape(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `{"unexpected":true}`}, nil
	})
	_, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"})
	if err == nil || err.Error() != "Scrape failed: unexpected response format" {
		t.Fatalf("err = %v, want Scrape failed: unexpected response format", err)
	}
}

// A missing transport is a configuration error, not a licence to dial the
// network: the executors must never build a live client behind the caller's
// back (M2).
func TestNilTransportIsAnExplicitConfigurationError(t *testing.T) {
	env := Env{BraveAPIKey: "brave-key", FirecrawlAPIKey: "firecrawl-key"}

	if _, err := Search(context.Background(), env, map[string]any{"query": "gleam"}); !errors.Is(err, ErrNoTransport) {
		t.Fatalf("Search err = %v, want ErrNoTransport", err)
	}
	if _, err := Scrape(context.Background(), env, map[string]any{"url": "https://x.com"}); !errors.Is(err, ErrNoTransport) {
		t.Fatalf("Scrape err = %v, want ErrNoTransport", err)
	}
}

// The caller's context must reach the transport unchanged so P1-06 can cancel
// an in-flight tool call.
func TestExecutorPassesContextToTransport(t *testing.T) {
	type contextKey string
	const key contextKey = "request"
	ctx := context.WithValue(context.Background(), key, "trace-1")

	env := testEnv(func(got context.Context, _ HTTPRequest) (Response, error) {
		if got.Value(key) != "trace-1" {
			t.Fatalf("transport context = %v, want the caller's context", got)
		}
		return Response{Status: 200, Body: `{"data":{"markdown":"# ok"}}`}, nil
	})

	if _, err := Scrape(ctx, env, map[string]any{"url": "https://x.com"}); err != nil {
		t.Fatalf("Scrape() error = %v", err)
	}
}

// DEV-6: over-limit inputs are rejected at the executor before the transport
// (and before the key lookup) ever runs, with the exact error strings.
func TestWebSearchRejectsOversizedQuery(t *testing.T) {
	query := strings.Repeat("a", 2049)
	_, err := Search(context.Background(), testEnv(noRequest(t)), map[string]any{"query": query})
	if err == nil || err.Error() != "web_search query exceeds 2048-byte limit" {
		t.Fatalf("err = %v, want web_search query exceeds 2048-byte limit", err)
	}
}

// The cap is applied before the configured-key check, so an oversized query
// reports the limit error even when the key is missing.
func TestWebSearchQueryCapPrecedesKeyLookup(t *testing.T) {
	env := testEnv(noRequest(t))
	env.BraveAPIKey = ""
	_, err := Search(context.Background(), env, map[string]any{"query": strings.Repeat("a", 2049)})
	if err == nil || err.Error() != "web_search query exceeds 2048-byte limit" {
		t.Fatalf("err = %v, want the limit error before the key error", err)
	}
}

// DEV-6 boundary: exactly 2048 bytes proceeds to the transport; one more byte
// is rejected.
func TestWebSearchQueryByteBoundary(t *testing.T) {
	calls := 0
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		calls++
		return Response{Status: 200, Body: braveBody}, nil
	})

	if _, err := Search(context.Background(), env, map[string]any{"query": strings.Repeat("a", 2048)}); err != nil {
		t.Fatalf("2048-byte query err = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1 for a 2048-byte query", calls)
	}

	if _, err := Search(context.Background(), env, map[string]any{"query": strings.Repeat("a", 2049)}); err == nil ||
		err.Error() != "web_search query exceeds 2048-byte limit" {
		t.Fatalf("2049-byte query err = %v, want the limit error", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d after the rejected query, want 1", calls)
	}
}

// DEV-6 counts bytes, not runes: 1024 two-byte runes are 2048 bytes and pass;
// 1025 are 2050 bytes and are rejected even though 1025 < 2048 runes.
func TestWebSearchQueryCountsBytesNotRunes(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: braveBody}, nil
	})

	if _, err := Search(context.Background(), env, map[string]any{"query": strings.Repeat("é", 1024)}); err != nil {
		t.Fatalf("2048-byte multibyte query err = %v, want nil", err)
	}
	if _, err := Search(context.Background(), env, map[string]any{"query": strings.Repeat("é", 1025)}); err == nil ||
		err.Error() != "web_search query exceeds 2048-byte limit" {
		t.Fatalf("2050-byte multibyte query err = %v, want the limit error", err)
	}
}

// DEV-6: an over-limit url is rejected before the transport and key lookup,
// with the exact error string.
func TestWebScrapeRejectsOversizedURL(t *testing.T) {
	target := strings.Repeat("a", 8193)
	_, err := Scrape(context.Background(), testEnv(noRequest(t)), map[string]any{"url": target})
	if err == nil || err.Error() != "web_scrape url exceeds 8192-byte limit" {
		t.Fatalf("err = %v, want web_scrape url exceeds 8192-byte limit", err)
	}
}

func TestWebScrapeURLCapPrecedesKeyLookup(t *testing.T) {
	env := testEnv(noRequest(t))
	env.FirecrawlAPIKey = ""
	_, err := Scrape(context.Background(), env, map[string]any{"url": strings.Repeat("a", 8193)})
	if err == nil || err.Error() != "web_scrape url exceeds 8192-byte limit" {
		t.Fatalf("err = %v, want the limit error before the key error", err)
	}
}

// DEV-6 boundary: exactly 8192 bytes proceeds to the transport; one more byte
// is rejected.
func TestWebScrapeURLByteBoundary(t *testing.T) {
	calls := 0
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		calls++
		return Response{Status: 200, Body: `{"data":{"markdown":"# ok"}}`}, nil
	})

	if _, err := Scrape(context.Background(), env, map[string]any{"url": strings.Repeat("a", 8192)}); err != nil {
		t.Fatalf("8192-byte url err = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1 for an 8192-byte url", calls)
	}

	if _, err := Scrape(context.Background(), env, map[string]any{"url": strings.Repeat("a", 8193)}); err == nil ||
		err.Error() != "web_scrape url exceeds 8192-byte limit" {
		t.Fatalf("8193-byte url err = %v, want the limit error", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d after the rejected url, want 1", calls)
	}
}

// DEV-6 counts bytes, not runes for the url as well: 4096 two-byte runes are
// 8192 bytes and pass; 4097 are 8194 bytes and are rejected.
func TestWebScrapeURLCountsBytesNotRunes(t *testing.T) {
	env := testEnv(func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `{"data":{"markdown":"# ok"}}`}, nil
	})

	if _, err := Scrape(context.Background(), env, map[string]any{"url": strings.Repeat("é", 4096)}); err != nil {
		t.Fatalf("8192-byte multibyte url err = %v, want nil", err)
	}
	if _, err := Scrape(context.Background(), env, map[string]any{"url": strings.Repeat("é", 4097)}); err == nil ||
		err.Error() != "web_scrape url exceeds 8192-byte limit" {
		t.Fatalf("8194-byte multibyte url err = %v, want the limit error", err)
	}
}

func equalHeaders(left, right []Header) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// TestWebSearchProviders pins each provider's request shape and result
// shaping. Every provider shares the same tool-visible output envelope.
func TestWebSearchProviders(t *testing.T) {
	tests := []struct {
		name        string
		env         func(Transport) Env
		wantMethod  Method
		wantURL     string
		wantHeaders []Header
		wantBody    string
		body        string
		wantTitle   string
	}{
		{
			name: "brave",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "brave", BraveAPIKey: "brave-key", Transport: transport}
			},
			wantMethod: Get,
			wantURL:    "https://api.search.brave.com/res/v1/web/search?q=go%20lang&count=5&search_lang=en",
			wantHeaders: []Header{
				{Name: "X-Subscription-Token", Value: "brave-key"},
				{Name: "Accept", Value: "application/json"},
			},
			body:      `{"web":{"results":[{"title":"Brave Go","url":"https://go.dev","description":"Brave says"}]}}`,
			wantTitle: "Brave Go",
		},
		{
			name: "firecrawl v2",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "firecrawl", FirecrawlAPIKey: "fc-key", Transport: transport}
			},
			wantMethod: Post,
			wantURL:    "https://api.firecrawl.dev/v2/search",
			wantHeaders: []Header{
				{Name: "Authorization", Value: "Bearer fc-key"},
				{Name: "Content-Type", Value: "application/json"},
			},
			wantBody:  `{"query":"go lang","limit":5}`,
			body:      `{"success":true,"data":{"web":[{"title":"Firecrawl Go","url":"https://go.dev","description":"Firecrawl says"}]}}`,
			wantTitle: "Firecrawl Go",
		},
		{
			name: "firecrawl v1 array",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "firecrawl", FirecrawlAPIKey: "fc-key", Transport: transport}
			},
			wantMethod: Post,
			wantURL:    "https://api.firecrawl.dev/v2/search",
			wantHeaders: []Header{
				{Name: "Authorization", Value: "Bearer fc-key"},
				{Name: "Content-Type", Value: "application/json"},
			},
			wantBody:  `{"query":"go lang","limit":5}`,
			body:      `{"success":true,"data":[{"title":"Firecrawl v1","url":"https://go.dev","description":"old shape"}]}`,
			wantTitle: "Firecrawl v1",
		},
		{
			name: "searxng",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "searxng", SearxngURL: "http://127.0.0.1:8888/", Transport: transport}
			},
			wantMethod:  Get,
			wantURL:     "http://127.0.0.1:8888/search?q=go%20lang&format=json",
			wantHeaders: []Header{{Name: "Accept", Value: "application/json"}},
			body:        `{"results":[{"title":"Searx Go","url":"https://go.dev","content":"Searx says"}]}`,
			wantTitle:   "Searx Go",
		},
		{
			name: "exa",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "exa", ExaAPIKey: "exa-key", Transport: transport}
			},
			wantMethod: Post,
			wantURL:    "https://api.exa.ai/search",
			wantHeaders: []Header{
				{Name: "x-api-key", Value: "exa-key"},
				{Name: "Content-Type", Value: "application/json"},
			},
			wantBody:  `{"query":"go lang","numResults":5}`,
			body:      `{"results":[{"title":"Exa Go","url":"https://go.dev","text":"Exa says"}]}`,
			wantTitle: "Exa Go",
		},
		{
			name: "tavily",
			env: func(transport Transport) Env {
				return Env{SearchProvider: "tavily", TavilyAPIKey: "tvly-key", Transport: transport}
			},
			wantMethod: Post,
			wantURL:    "https://api.tavily.com/search",
			wantHeaders: []Header{
				{Name: "Authorization", Value: "Bearer tvly-key"},
				{Name: "Content-Type", Value: "application/json"},
			},
			wantBody:  `{"query":"go lang","max_results":5}`,
			body:      `{"results":[{"title":"Tavily Go","url":"https://go.dev","content":"Tavily says"}]}`,
			wantTitle: "Tavily Go",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var captured HTTPRequest
			env := test.env(func(_ context.Context, request HTTPRequest) (Response, error) {
				captured = request
				return Response{Status: 200, Body: test.body}, nil
			})

			text, err := Search(context.Background(), env, map[string]any{"query": "go lang"})
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if captured.Method != test.wantMethod {
				t.Errorf("method = %v, want %v", captured.Method, test.wantMethod)
			}
			if captured.URL != test.wantURL {
				t.Errorf("url = %q, want %q", captured.URL, test.wantURL)
			}
			if !equalHeaders(captured.Headers, test.wantHeaders) {
				t.Errorf("headers = %#v, want %#v", captured.Headers, test.wantHeaders)
			}
			if captured.Body != test.wantBody {
				t.Errorf("body = %q, want %q", captured.Body, test.wantBody)
			}
			if !strings.Contains(text, "<title>"+test.wantTitle+"</title>") {
				t.Errorf("text = %q, want title %q", text, test.wantTitle)
			}
		})
	}
}

// Each provider's missing credential is its own loud error, before any request.
func TestWebSearchProviderRequiresItsCredential(t *testing.T) {
	tests := []struct {
		env  Env
		want string
	}{
		{Env{SearchProvider: "brave"}, "Brave API key not configured"},
		{Env{SearchProvider: "firecrawl"}, "Firecrawl API key not configured"},
		{Env{SearchProvider: "searxng"}, "SearXNG URL not configured"},
		{Env{SearchProvider: "exa"}, "Exa API key not configured"},
		{Env{SearchProvider: "tavily"}, "Tavily API key not configured"},
	}
	for _, test := range tests {
		test.env.Transport = noRequest(t)
		_, err := Search(context.Background(), test.env, map[string]any{"query": "go"})
		if err == nil || err.Error() != test.want {
			t.Errorf("provider %q err = %v, want %q", test.env.SearchProvider, err, test.want)
		}
	}
}

func TestWebSearchUnknownProvider(t *testing.T) {
	env := testEnv(noRequest(t))
	env.SearchProvider = "banana"
	_, err := Search(context.Background(), env, map[string]any{"query": "go"})
	if err == nil || err.Error() != `unknown search provider "banana"` {
		t.Fatalf("err = %v, want unknown search provider", err)
	}
}

const duckduckgoLiteBody = `<html><body><table>
<tr><td><a rel="nofollow" href="https://go.dev" class='result-link'>Go <b>Lang</b></a></td></tr>
<tr><td class='result-snippet'>The Go &amp; site</td></tr>
<tr><td><a rel="nofollow" href="https://example.com" class='result-link'>Example</a></td></tr>
<tr><td class='result-snippet'>Second snippet</td></tr>
</table></body></html>`

func TestWebSearchDuckDuckGo(t *testing.T) {
	var captured HTTPRequest
	env := Env{SearchProvider: "duckduckgo", Transport: func(_ context.Context, request HTTPRequest) (Response, error) {
		captured = request
		return Response{Status: 200, Body: duckduckgoLiteBody}, nil
	}}

	text, err := Search(context.Background(), env, map[string]any{"query": "go lang"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if captured.Method != Post || captured.URL != "https://lite.duckduckgo.com/lite/" {
		t.Fatalf("request = %v %s, want POST lite endpoint", captured.Method, captured.URL)
	}
	if captured.Body != "q=go%20lang&kl=us-en" {
		t.Fatalf("body = %q", captured.Body)
	}
	if got := captured.Headers[0]; got != (Header{Name: "Content-Type", Value: "application/x-www-form-urlencoded"}) {
		t.Fatalf("first header = %#v", got)
	}
	for _, want := range []string{
		"<title>Go Lang</title>",
		"<url>https://go.dev</url>",
		"<description>The Go &amp; site</description>",
		"<title>Example</title>",
		"<description>Second snippet</description>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text = %q, want %q", text, want)
		}
	}
}

// The html.duckduckgo.com variant wraps links in the /l/?uddg= redirect and
// uses different class names; both are decoded.
func TestWebSearchDuckDuckGoRedirectShape(t *testing.T) {
	body := `<div class="result"><a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org%2Fdocs&amp;rut=abc">Docs</a>` +
		`<a class="result__snippet" href="x">Read <em>this</em></a></div>`
	env := Env{SearchProvider: "duckduckgo", Transport: func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: body}, nil
	}}

	text, err := Search(context.Background(), env, map[string]any{"query": "docs"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if !strings.Contains(text, "<url>https://example.org/docs</url>") {
		t.Errorf("text = %q, want the unwrapped uddg URL", text)
	}
	if !strings.Contains(text, "<description>Read this</description>") {
		t.Errorf("text = %q, want the tag-stripped snippet", text)
	}
}

func TestWebSearchDuckDuckGoChallenge(t *testing.T) {
	env := Env{SearchProvider: "duckduckgo", Transport: func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `<div class="anomaly-modal">Unfortunately, bots use DuckDuckGo too.</div>`}, nil
	}}
	_, err := Search(context.Background(), env, map[string]any{"query": "go"})
	if err == nil || err.Error() != "Search failed: DuckDuckGo returned a bot challenge" {
		t.Fatalf("err = %v, want the bot-challenge error", err)
	}
}

func TestWebSearchDuckDuckGoNoResults(t *testing.T) {
	env := Env{SearchProvider: "duckduckgo", Transport: func(context.Context, HTTPRequest) (Response, error) {
		return Response{Status: 200, Body: `<html><body>nothing here</body></html>`}, nil
	}}
	text, err := Search(context.Background(), env, map[string]any{"query": "go"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if text != "No search results found." {
		t.Fatalf("text = %q, want the empty-results marker", text)
	}
}
