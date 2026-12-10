package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

// Route paths served (or reserved) by the CLI surface.
const (
	// RouteChat is the chat controller route (P1-05).
	RouteChat = "/api/cli/chat"
	// RouteModels is the model catalog route (P1-04).
	RouteModels = "/api/cli/models"
	// RouteHealthz is the unauthenticated liveness probe (P1-10).
	RouteHealthz = "/healthz"
	// RouteReadyz is the unauthenticated readiness probe (P1-10).
	RouteReadyz = "/readyz"
	// RouteMetrics is the admin-only metrics endpoint (P2-05). It is mounted
	// but deny-by-default: the handler answers 302 to /admin/login until P3
	// admin sessions supply the allow-checker (ADR 0012).
	RouteMetrics = "/metrics"
)

const (
	defaultRequestBodyLimitMB = 16
	cliPathPrefix             = "/api/cli/"
)

// errorBody is the pre-stream controller error shape: {"error","message"} in
// that order. json.Marshal emits it without a trailing newline, which the
// byte-exact wire contract requires.
type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSONError(writer http.ResponseWriter, status int, code, message string) {
	payload, err := json.Marshal(errorBody{Error: code, Message: message})
	if err != nil {
		// Marshaling two strings cannot fail; fall back to an empty body rather
		// than panicking in an error path.
		payload = nil
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if len(payload) > 0 {
		_, _ = writer.Write(payload)
	}
}

// Snapshot is one immutable serving generation: the resolved config and the
// instance composed from it. A request captures exactly one Snapshot.
type Snapshot struct {
	Config   *config.Config
	Instance *instance.Instance
}

// SnapshotSource supplies the active generation. The static implementation
// below serves boot and tests; P3-08's reload supplies an atomic
// implementation with the same contract.
type SnapshotSource interface {
	Current() Snapshot
}

// StaticSource is a fixed SnapshotSource for boot and tests.
type StaticSource struct {
	snapshot Snapshot
}

var (
	_ http.Handler   = (*Server)(nil)
	_ SnapshotSource = StaticSource{}
)

// NewStaticSource returns a SnapshotSource that always reports snapshot.
func NewStaticSource(snapshot Snapshot) StaticSource {
	return StaticSource{snapshot: snapshot}
}

// Current returns the fixed snapshot.
func (source StaticSource) Current() Snapshot {
	return source.snapshot
}

// snapshotConfigSource adapts a SnapshotSource to the health package's
// config-only source. Health therefore reads the same generation source the
// request shell uses, never a second holder.
type snapshotConfigSource struct {
	source SnapshotSource
}

func (adapter snapshotConfigSource) Current() *config.Config {
	return adapter.source.Current().Config
}

// ChatHandler serves POST /api/cli/chat. It receives the request scope so it
// never re-captures the snapshot or re-parses the body.
type ChatHandler interface {
	ServeChat(writer http.ResponseWriter, request *http.Request, scope *Scope)
}

// ModelsHandler serves GET /api/cli/models.
type ModelsHandler interface {
	ServeModels(writer http.ResponseWriter, request *http.Request, scope *Scope)
}

// Options configures the HTTP server shell. SnapshotSource and Logger are
// required; Now defaults to time.Now, and nil Chat/Models handlers answer 503
// until P1-04/P1-05 wire them.
type Options struct {
	SnapshotSource SnapshotSource
	Logger         *observability.Logger
	Now            func() time.Time
	Readiness      []ReadinessCheck
	Chat           ChatHandler
	Models         ModelsHandler
	// Metrics is the process metrics registry served on /metrics. A nil
	// registry still mounts the endpoint with empty families.
	Metrics *observability.Metrics
	// MetricsAuth gates /metrics on an authenticated admin session. Nil denies
	// every request (blueprint 3.9).
	MetricsAuth AuthChecker
	// Admin is the prefix-mounted admin application (P3-04). Nil leaves the
	// admin surface unmounted and the CLI 404 catch-all in place.
	Admin http.Handler
	// AdminPrefix is the admin mount prefix (already normalized by
	// admin.NormalizePrefix; "" mounts at the root). Ignored when Admin is nil.
	AdminPrefix string
}

// Server is the CLI HTTP surface: routing, auth, request scope, body handling,
// logging, and panic recovery. It owns no listener or http.Server; boot wiring
// constructs those around Handler.
type Server struct {
	mux         *http.ServeMux
	handler     http.Handler
	source      SnapshotSource
	chat        ChatHandler
	models      ModelsHandler
	metrics     *MetricsHandler
	admin       http.Handler
	adminPrefix string
}

// New builds the server shell. Invalid wiring is reported as an error rather
// than a panic so boot can fail with an operator-facing message.
func New(options Options) (*Server, error) {
	if options.SnapshotSource == nil {
		return nil, errors.New("httpapi: SnapshotSource is required")
	}
	if options.Logger == nil {
		return nil, errors.New("httpapi: Logger is required")
	}

	now := options.Now
	if now == nil {
		now = time.Now
	}

	adminPrefix := options.AdminPrefix
	if adminPrefix == "/" {
		adminPrefix = ""
	}
	if options.Admin != nil && adminPrefix != "" {
		for _, reserved := range []string{"/api/cli", RouteChat, RouteModels, RouteHealthz, RouteReadyz, RouteMetrics} {
			if adminPrefixConflicts(adminPrefix, reserved) {
				return nil, fmt.Errorf("httpapi: admin prefix %q conflicts with a reserved route", adminPrefix)
			}
		}
	}

	loginPath := ""
	if options.Admin != nil {
		loginPath = adminPrefix + "/login"
		if adminPrefix == "" {
			loginPath = "/login"
		}
	}

	server := &Server{
		source:      options.SnapshotSource,
		chat:        options.Chat,
		models:      options.Models,
		metrics:     NewMetricsHandler(MetricsOptions{Registry: options.Metrics, Auth: options.MetricsAuth, LoginPath: loginPath}),
		admin:       options.Admin,
		adminPrefix: adminPrefix,
	}

	// The request log labels admin traffic as "admin" instead of folding it
	// into the CLI's not_found bucket. A root-mounted admin owns every
	// unmatched path, so it passes "/".
	labelPrefix := ""
	if options.Admin != nil {
		labelPrefix = adminPrefix
		if labelPrefix == "" {
			labelPrefix = "/"
		}
	}

	health := NewHealth(snapshotConfigSource{source: options.SnapshotSource}, options.Readiness...)
	server.mux = server.newMux(health)
	server.handler = requestMiddleware(http.HandlerFunc(server.dispatch), options.SnapshotSource, options.Logger, now, labelPrefix)
	return server, nil
}

// Handler returns the root handler, including logging, panic recovery, auth,
// body handling, and routing.
func (server *Server) Handler() http.Handler {
	return server.handler
}

// ServeHTTP implements http.Handler by delegating to the configured chain.
func (server *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	server.handler.ServeHTTP(writer, request)
}

func (server *Server) newMux(health *Health) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("POST "+RouteChat, server.serveChat)
	mux.HandleFunc(RouteChat, notFound)
	mux.HandleFunc("GET "+RouteModels, server.serveModels)
	mux.HandleFunc(RouteModels, notFound)

	// Metrics is always mounted; its handler enforces the admin-session gate
	// (302 to admin login) and P2 wiring deliberately supplies no allow-checker.
	mux.HandleFunc("GET "+RouteMetrics, server.metrics.ServeMetrics)
	mux.HandleFunc(RouteMetrics, notFound)

	health.Mount(mux)
	// Health's method-scoped patterns otherwise let ServeMux auto-answer a
	// wrong method with 405; these method-less fallbacks keep D4's 404 shape.
	mux.HandleFunc(RouteHealthz, notFound)
	mux.HandleFunc(RouteReadyz, notFound)

	// Admin is the separate UI surface (P3-04): mounted at its own prefix,
	// never behind the CLI bearer auth. It owns the catch-all only when the
	// operator mounted it at the root; otherwise the CLI 404 stays.
	if server.admin != nil && server.adminPrefix == "" {
		mux.Handle("/", server.admin)
	} else {
		// Catch-all: unknown paths and wrong methods with no closer fallback.
		mux.HandleFunc("/", notFound)
	}
	if server.admin != nil && server.adminPrefix != "" {
		mux.Handle(server.adminPrefix+"/", server.admin)
		mux.Handle(server.adminPrefix, server.admin)
	}

	return mux
}

// dispatch applies the path-prefix auth gate and chat body handling before
// routing. Auth runs before dispatch (the reference plug order), so a
// wrong-method request under /api/cli/ without a token is 401, not 404.
func (server *Server) dispatch(writer http.ResponseWriter, request *http.Request) {
	scope, ok := ScopeFromContext(request.Context())
	if !ok {
		writeJSONError(writer, http.StatusInternalServerError, "internal_error", "Internal server error")
		return
	}

	if strings.HasPrefix(request.URL.Path, cliPathPrefix) {
		var token string
		if scope.Config != nil {
			token = scope.Config.AuthToken.Value()
		}
		if !authorized(request, token) {
			writeJSONError(writer, http.StatusUnauthorized, "unauthorized", "Invalid or missing bearer token")
			return
		}
	}

	if request.Method == http.MethodPost && request.URL.Path == RouteChat {
		if !decodeRequestBody(writer, request, bodyLimitBytes(scope.Config), scope) {
			return
		}
	}

	server.mux.ServeHTTP(writer, request)
}

func (server *Server) serveChat(writer http.ResponseWriter, request *http.Request) {
	if server.chat == nil {
		writeJSONError(writer, http.StatusServiceUnavailable, "unavailable", "Handler not configured")
		return
	}
	scope, _ := ScopeFromContext(request.Context())
	server.chat.ServeChat(writer, request, scope)
}

func (server *Server) serveModels(writer http.ResponseWriter, request *http.Request) {
	if server.models == nil {
		writeJSONError(writer, http.StatusServiceUnavailable, "unavailable", "Handler not configured")
		return
	}
	scope, _ := ScopeFromContext(request.Context())
	server.models.ServeModels(writer, request, scope)
}

func notFound(writer http.ResponseWriter, _ *http.Request) {
	writeJSONError(writer, http.StatusNotFound, "not_found", "No such route")
}

func bodyLimitBytes(cfg *config.Config) int64 {
	megabytes := defaultRequestBodyLimitMB
	if cfg != nil && cfg.RequestBodyLimitMB > 0 {
		megabytes = cfg.RequestBodyLimitMB
	}
	return int64(megabytes) * 1024 * 1024
}

// adminPrefixConflicts reports whether mounting admin at prefix would overlap
// a reserved route. Equality is a conflict, and so is overlap in either
// direction: an ancestor of the route captures its namespace, and a descendant
// of /api/cli sits behind the CLI bearer gate that dispatch applies before
// routing (the admin surface must never require the CLI token).
func adminPrefixConflicts(prefix, reserved string) bool {
	return reserved == prefix ||
		strings.HasPrefix(reserved, prefix+"/") ||
		strings.HasPrefix(prefix, reserved+"/")
}

// routeLabel names the route for request logs. Unknown paths share one label
// so a flood of scanner traffic does not explode log cardinality. adminPrefix
// ("/" for a root mount, "" when admin is unmounted) labels admin traffic.
func routeLabel(request *http.Request, adminPrefix string) string {
	switch request.URL.Path {
	case RouteChat, RouteModels, RouteHealthz, RouteReadyz, RouteMetrics:
		return request.Method + " " + request.URL.Path
	}
	if adminPrefix != "" {
		if adminPrefix == "/" || request.URL.Path == adminPrefix ||
			strings.HasPrefix(request.URL.Path, adminPrefix+"/") {
			return "admin"
		}
	}
	return "not_found"
}
