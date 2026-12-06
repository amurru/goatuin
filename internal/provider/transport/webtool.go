package transport

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"

	"github.com/amurru/goatuin/internal/webtools"
)

// allowedWebToolHosts is the fixed-host allowlist for the production web-tool
// transport (P2-03, decision D14): the executors only ever build these two
// HTTPS endpoints, and web_scrape targets travel in the Firecrawl body, never
// as a dial target.
var allowedWebToolHosts = map[string]struct{}{
	"api.search.brave.com": {},
	"api.firecrawl.dev":    {},
}

// isAllowedWebToolHost reports whether host may be dialed on the production
// path: exactly one of the fixed web-tool API hosts (case-insensitive), or a
// loopback literal. The loopback carve-out exists so httptest-based tests can
// exercise the production guarded client end to end; it is consistent with
// DEV-2, which explicitly permits loopback, and the P1-12 dial-time guard
// still blocks link-local/metadata below it. Hostnames that merely resolve
// to loopback (such as "localhost") are not exempt: only literal loopback IPs
// pass, everything else needs an exact allowlist hit.
func isAllowedWebToolHost(host string) bool {
	if _, ok := allowedWebToolHosts[strings.ToLower(host)]; ok {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return true
	}
	return false
}

// NewWebToolsTransport adapts an *http.Client to the pure webtools.Transport
// seam used by the server-side web_search and web_scrape executors (P2-03).
//
// A nil client selects the guarded P1-12 client: the dial-time egress guard,
// no redirect following, and no environment proxies. The production (nil)
// path additionally asserts the dialed host is exactly api.search.brave.com
// or api.firecrawl.dev (loopback literals exempt so httptest servers can
// exercise this path; see isAllowedWebToolHost) before dialing, so a future
// executor regression or a new caller cannot turn this adapter into an SSRF
// primitive to arbitrary public hosts. A non-nil client is cloned with
// http.ErrUseLastResponse forced on, so a 3xx from Brave or Firecrawl can
// never retarget the request. Redirects are the one way a fixed API host
// could otherwise send goatuin to an arbitrary URL; the executors themselves
// only ever build the two fixed HTTPS endpoints, and the web_scrape target
// URL travels in the Firecrawl body, never as a dial target.
//
// A non-nil client skips the host allowlist: it is the injected-client path
// for tests and the composition root, which is trusted to dial its own
// targets (httptest loopback servers). Production callers pass nil.
//
// Each call applies the request's own timeout (10s for Brave, 35s for
// Firecrawl) on top of the caller's context. The extra deadline never detaches
// the caller's cancellation, so P1-06 can still abort an in-flight tool call on
// client disconnect or turn end. The request URL is passed through verbatim,
// preserving its query string.
//
// The adapter lives here, below internal/instance and outside internal/webtools,
// because blueprint 3.2 confines net/http to the HTTP surface and this package,
// while the instance composition must be able to construct the production
// default without importing internal/httpapi (which sits above it; ADR 0008
// keeps the public facade at internal/httpapi/transport).
func NewWebToolsTransport(client *http.Client) webtools.Transport {
	enforceAllowlist := client == nil
	client = webToolsClient(client)
	return func(ctx context.Context, request webtools.HTTPRequest) (webtools.Response, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		if request.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, request.Timeout)
			defer cancel()
		}

		method := http.MethodGet
		if request.Method == webtools.Post {
			method = http.MethodPost
		}

		var body io.Reader
		if request.Body != "" {
			body = strings.NewReader(request.Body)
		}

		outbound, err := http.NewRequestWithContext(ctx, method, request.URL, body)
		if err != nil {
			return webtools.Response{}, err
		}
		for _, header := range request.Headers {
			outbound.Header.Add(header.Name, header.Value)
		}

		if enforceAllowlist && !isAllowedWebToolHost(outbound.URL.Hostname()) {
			return webtools.Response{}, fmt.Errorf(
				"webtools: refusing to dial host %q: not in the web-tool allowlist",
				outbound.URL.Hostname(),
			)
		}

		response, err := client.Do(outbound)
		if err != nil {
			return webtools.Response{}, err
		}
		defer response.Body.Close()

		payload, err := io.ReadAll(response.Body)
		if err != nil {
			return webtools.Response{}, err
		}
		return webtools.Response{Status: response.StatusCode, Body: string(payload)}, nil
	}
}

// webToolsClient resolves the client policy for one web-tools transport. The
// injected client is cloned so forcing the redirect policy never mutates the
// caller's value; it also skips the production host allowlist (test-only
// trust requirement: tests dial httptest loopback servers through it). A nil
// client selects the shared guarded construction; the allowlist is then
// enforced per request by the caller.
func webToolsClient(client *http.Client) *http.Client {
	if client == nil {
		return NewClient(nil)
	}

	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}
