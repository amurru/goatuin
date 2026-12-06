// Package transport provides the production net/http implementation of the
// web-tool Transport seam.
//
// It lives at the HTTP surface (internal/httpapi/transport) because blueprint
// 3.2 confines net/http to the HTTP-surface packages plus the two engine-side
// exceptions (provider, engine/driver). The pure internal/webtools package
// keeps only the Transport interface and its request/response types, matching
// the reference split where the FFI transport lives outside the pure module.
package transport

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/amurru/goatuin/internal/webtools"
)

// New returns the production webtools.Transport: a plain net/http client that
// preserves upstream status codes (4xx/5xx are responses, not errors) and
// applies the caller's context plus the request's own timeout.
func New() webtools.Transport {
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

		response, err := http.DefaultClient.Do(outbound)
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
