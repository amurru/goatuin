package httpapi

// This file is the P2-05 /metrics endpoint (blueprint 3.9/P2-05). The registry
// itself lives in internal/observability and stays net/http-free; this file is
// the HTTP adapter that gates the exposition and writes it.

import (
	"io"
	"net/http"

	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/observability"
)

const (
	// adminLoginPath is where an unauthenticated /metrics scrape is sent. Admin
	// sessions do not exist until P3, so every P2 scrape lands here; the 302
	// (never 401) keeps the endpoint authenticated-by-session rather than
	// advertising a bearer gate it does not honour (blueprint 3.9).
	adminLoginPath = "/admin/login"
	// metricsContentType is the Prometheus text exposition content type
	// (version 0.0.4).
	metricsContentType = "text/plain; version=0.0.4; charset=utf-8"
)

// AuthChecker reports whether a request carries an authenticated admin session.
// P3 supplies the real session-cookie checker; until then the zero value (nil)
// denies.
type AuthChecker func(request *http.Request) bool

// MetricsOptions wires the metrics handler. Both fields are optional: a nil
// Registry serves an empty registry (the families still appear with zero
// values), and a nil Auth denies every request.
type MetricsOptions struct {
	// Registry is the shared process metrics registry.
	Registry *observability.Metrics
	// Auth gates the endpoint on an authenticated admin session.
	Auth AuthChecker
	// LoginPath is where unauthenticated scrapes are redirected. Empty
	// selects /admin/login (the default admin prefix).
	LoginPath string
}

// MetricsHandler serves GET /metrics. It is immutable after construction and
// therefore safe for concurrent scrapes.
type MetricsHandler struct {
	registry  *observability.Metrics
	auth      AuthChecker
	loginPath string
}

// NewMetricsHandler builds the exposition handler. A nil registry gets an empty
// one so the route always mounts; a nil auth checker denies by default.
func NewMetricsHandler(options MetricsOptions) *MetricsHandler {
	registry := options.Registry
	if registry == nil {
		registry = observability.NewMetrics(observability.MetricsOptions{})
	}
	loginPath := options.LoginPath
	if loginPath == "" {
		loginPath = adminLoginPath
	}
	return &MetricsHandler{registry: registry, auth: options.Auth, loginPath: loginPath}
}

// ServeMetrics serves the registry text. Unauthenticated requests are redirected
// to admin login with 302; there is no open mode and no 401 (blueprint 3.9).
func (handler *MetricsHandler) ServeMetrics(writer http.ResponseWriter, request *http.Request) {
	if handler.auth == nil || !handler.auth(request) {
		http.Redirect(writer, request, handler.loginPath, http.StatusFound)
		return
	}

	writer.Header().Set("Content-Type", metricsContentType)
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, handler.registry.Text())
}

// metricsSink instruments the keepalive path. The driver's keepalive policy
// talks to the per-turn sink directly, so the one metric that has no observer
// event (keepalive_sent_total) is counted here, after the inner sink actually
// wrote the comment. Every other EventSink method is promoted from the wrapped
// sseSink unchanged.
type metricsSink struct {
	*sseSink
	registry *observability.Metrics
}

var (
	_ driver.EventSink          = (*metricsSink)(nil)
	_ driver.FrameRecordingSink = (*metricsSink)(nil)
	_ driver.KeepaliveSink      = (*metricsSink)(nil)
)

func newMetricsSink(inner *sseSink, registry *observability.Metrics) *metricsSink {
	return &metricsSink{sseSink: inner, registry: registry}
}

// SendKeepalive forwards to the wrapped sink and counts the comment only when
// the sink was eligible (connected, not terminal) and the write did not mark it
// disconnected.
func (sink *metricsSink) SendKeepalive() {
	if sink.sseSink.disconnect || sink.sseSink.terminal {
		return
	}
	sink.sseSink.SendKeepalive()
	if !sink.sseSink.disconnect {
		sink.registry.ObserveKeepalive()
	}
}
