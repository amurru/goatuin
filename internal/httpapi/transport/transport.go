// Package transport provides the production net/http implementation of the
// web-tool Transport seam.
//
// It lives at the HTTP surface (internal/httpapi/transport) because blueprint
// 3.2 confines net/http to the HTTP-surface packages plus the two engine-side
// exceptions (provider, engine/driver). The pure internal/webtools package
// keeps only the Transport interface and its request/response types, matching
// the reference split where the FFI transport lives outside the pure module.
//
// The adapter itself lives in internal/provider/transport so internal/instance
// can construct the production default without importing the HTTP surface above
// it; this facade keeps the ADR 0008 public location and the existing callers.
package transport

import (
	"net/http"

	guarded "github.com/amurru/goatuin/internal/provider/transport"
	"github.com/amurru/goatuin/internal/webtools"
)

// New returns the production webtools.Transport backed by the P1-12 guarded
// client: a dial-time egress guard, no redirect following, and no environment
// proxies. Each request keeps its own timeout (10s Brave / 35s Firecrawl).
func New() webtools.Transport {
	return NewWithClient(nil)
}

// NewWithClient returns a webtools.Transport backed by client. A nil client
// selects the guarded default; a non-nil client is cloned with redirect
// following disabled so a 3xx cannot retarget a fixed web-tool API host.
func NewWithClient(client *http.Client) webtools.Transport {
	return guarded.NewWebToolsTransport(client)
}
