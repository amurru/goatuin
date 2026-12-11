package admin

// The admin HTTP shell (P3-04): a prefix-mounted http.Handler that owns the
// admin session surface, the embedded templates and static assets, and the
// stub pages the later P3 specs fill in.
//
// The app is deliberately separate from the CLI surface: it is mounted at
// admin.prefix and nothing here reads the CLI bearer token, while the CLI
// handlers never read the admin cookies (blueprint 3.9). Page bodies are
// html/template with contextual autoescaping; no template ever marks content
// trusted, so conversation text, config text, and request payloads render
// escaped.

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/httpapi"
	"github.com/amurru/goatuin/internal/observability/inspector"
	providertransport "github.com/amurru/goatuin/internal/provider/transport"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// DefaultPrefix is the mount prefix when the operator configured none.
	DefaultPrefix = "/admin"
	// BodyLimit is the 2 MiB cap every admin route enforces (D21). The login
	// route is the one exception: 4 KiB per DEV-3 (see middleware.go).
	BodyLimit int64 = 2 << 20
)

//go:embed templates/*.gohtml static/*
var assets embed.FS

// AppOptions configures the admin application. Only Store is required in
// practice: a nil or no-op store renders the "store not configured" page.
type AppOptions struct {
	// Store is the persistence seam. store.NoopStore (the empty-db_path
	// deployment) disables the admin pages with a styled 503.
	Store store.Store
	// Prefix is the mount prefix. Empty selects /admin; "/" mounts at root.
	Prefix string
	// SessionTTL is the admin session lifetime (admin.session_ttl_hours).
	SessionTTL time.Duration
	// SecureCookies forces the Secure cookie flag behind a TLS-terminating
	// proxy. TLS requests get it automatically.
	SecureCookies bool
	// Now is the clock (tests inject one).
	Now func() time.Time
	// Config is the live configuration accessor. It may be nil in tests.
	Config func() *appconfig.Config
	// Logger receives admin errors. Nil discards them.
	Logger *slog.Logger
	// Version is the build identity shown on the dashboard.
	Version string
	// Revision is the VCS revision shown on the dashboard. Empty falls back
	// to the VCS stamp embedded in the binary.
	Revision string
	// StartedAt is the process start time the uptime display counts from.
	// Zero selects the moment NewApp runs.
	StartedAt time.Time
	// ProbeClient issues the dashboard's model reachability probes. Nil
	// selects a client with the blueprint's 2s timeout.
	ProbeClient *http.Client
	// Inspector is the process-wide request ring the inspector pages read.
	// Nil renders the pages from the persisted store only.
	Inspector *inspector.Ring
	// Reload applies a just-saved configuration through the same path SIGHUP
	// uses (internal/config.Reload, instance rebuild, snapshot swap). Nil
	// keeps saving available but reports that a reload is not wired.
	Reload func() (*appconfig.ReloadResult, error)
	// Chat runs playground turns through the same controller as
	// /api/cli/chat (P3-09). Nil disables sending; the page still lists and
	// deletes conversations.
	Chat httpapi.ChatHandler
	// Snapshot supplies the current serving generation (config + instance)
	// for playground turns. Each turn captures it once, like the CLI request
	// shell (3.10). Nil disables sending.
	Snapshot func() httpapi.Snapshot
}

// conversationView is one playground conversation with its messages.
type conversationView struct {
	Conversation store.PlaygroundConversation
	Messages     []store.PlaygroundMessage
}

// pageData is the shared template payload. Every page-specific field is
// optional; templates only read what they use.
type pageData struct {
	Title    string
	Prefix   string
	Version  string
	Error    string
	Message  string
	Username string
	// Authenticated controls the nav and the logout form (which needs the
	// session CSRF token).
	Authenticated bool
	CSRFToken     string

	ConfigPath        string
	SessionTTLHours   int
	ModelCount        int
	ConversationCount int

	// Config editor (P3-07): the masked TOML document, the hidden-field
	// fingerprint of its masking input, and the D15 literal-header warnings.
	ConfigText        string
	ConfigFingerprint string
	ConfigWarnings    []string

	Requests      []store.RequestSummary
	Request       store.RequestDetail
	Conversations []conversationView
	Selected      *conversationView
	Models        []playgroundModel
	Usage         *usageView
	Dashboard     *dashboardView
}

// App is the prefix-mounted admin application. It is immutable after
// construction (the store and session manager are safe for concurrent use), so
// it is safe to serve from many goroutines.
type App struct {
	prefix        string
	store         store.Store
	sessions      *SessionManager
	guard         *Guard
	templates     *template.Template
	static        http.Handler
	config        func() *appconfig.Config
	logger        *slog.Logger
	version       string
	revision      string
	inspector     *inspector.Ring
	secureCookies bool
	now           func() time.Time
	startedAt     time.Time
	probeClient   *http.Client
	reachability  *reachabilityCache
	reload        func() (*appconfig.ReloadResult, error)
	chat          httpapi.ChatHandler
	snapshot      func() httpapi.Snapshot
	mux           *http.ServeMux
}

var _ http.Handler = (*App)(nil)

// NormalizePrefix canonicalizes an admin mount prefix: a missing leading slash
// is added, trailing slashes are removed, and the root mount ("/") becomes "".
// The empty input selects the /admin default. Both the HTTP server mount and
// the app itself use the same canonical value so their routes always agree.
func NormalizePrefix(prefix string) string {
	if prefix == "" {
		return DefaultPrefix
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return strings.TrimRight(prefix, "/")
}

// NewApp builds the admin application. Invalid embedded assets are reported as
// an error rather than a panic so boot can fail with an operator message.
func NewApp(options AppOptions) (*App, error) {
	app := &App{
		prefix:        NormalizePrefix(options.Prefix),
		store:         options.Store,
		config:        options.Config,
		logger:        options.Logger,
		version:       options.Version,
		revision:      options.Revision,
		inspector:     options.Inspector,
		secureCookies: options.SecureCookies,
		now:           options.Now,
		reload:        options.Reload,
		chat:          options.Chat,
		snapshot:      options.Snapshot,
	}
	if app.logger == nil {
		app.logger = slog.New(slog.DiscardHandler)
	}
	if app.now == nil {
		app.now = func() time.Time { return time.Now().UTC() }
	}
	app.startedAt = options.StartedAt
	if app.startedAt.IsZero() {
		app.startedAt = app.now()
	}
	probeClient := options.ProbeClient
	if probeClient == nil {
		// The guarded P1-12 client: dial-time egress guard (DEV-2/D30), no
		// environment proxies. Its redirect policy is enforced below even for
		// an injected client.
		probeClient = providertransport.NewClient(nil)
		probeClient.Timeout = probeTimeout
	} else {
		cloned := *probeClient
		probeClient = &cloned
	}
	// A 3xx is already an answer: following one would retarget the probe at a
	// host the dial guard never validated (the configured endpoint was the
	// only checked destination).
	probeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	app.probeClient = probeClient
	app.reachability = newReachabilityCache()
	app.sessions = NewSessionManager(app.store, SessionOptions{
		TTL:           options.SessionTTL,
		SecureCookies: options.SecureCookies,
		Now:           options.Now,
	})
	app.guard = NewGuard(GuardOptions{Now: options.Now})

	templates, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	app.templates = templates

	staticFiles, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, fmt.Errorf("admin: embedded static assets: %w", err)
	}
	app.static = http.StripPrefix("/static/", http.FileServer(http.FS(staticFiles)))
	app.mux = app.newMux()
	return app, nil
}

// parseTemplates loads every embedded template with the shared function map.
func parseTemplates() (*template.Template, error) {
	funcs := template.FuncMap{
		"timefmt": func(value time.Time) string {
			if value.IsZero() {
				return "-"
			}
			return value.UTC().Format("2006-01-02 15:04:05 UTC")
		},
	}
	parsed, err := template.New("admin").Funcs(funcs).ParseFS(assets, "templates/*.gohtml")
	if err != nil {
		return nil, fmt.Errorf("admin: parse templates: %w", err)
	}
	return parsed, nil
}

// newMux registers the prefix-relative routes. The trailing catch-all keeps
// every unknown path (and wrong method) an admin-styled 404 instead of Go's
// automatic 405.
func (app *App) newMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /login", app.getLogin)
	mux.HandleFunc("POST /login", app.postLogin)
	mux.HandleFunc("POST /logout", app.requireSession(app.postLogout))

	mux.HandleFunc("GET /{$}", app.requireSession(app.getDashboard))
	mux.HandleFunc("GET /requests", app.requireSession(app.getRequests))
	mux.HandleFunc("GET /requests/{id}", app.requireSession(app.getRequest))
	mux.HandleFunc("GET /config", app.requireSession(app.getConfig))
	mux.HandleFunc("POST /config", app.requireSession(app.postConfig))
	mux.HandleFunc("GET /playground", app.requireSession(app.getPlayground))
	mux.HandleFunc("POST /playground/chat", app.requireSession(app.postPlaygroundChat))
	mux.HandleFunc("POST /playground/delete", app.requireSession(app.postPlaygroundDelete))
	mux.HandleFunc("GET /usage", app.requireSession(app.getUsage))

	mux.HandleFunc("/", app.notFound)
	return mux
}

// ServeHTTP is the app entry point: security headers on every response, a
// panic recovery that renders the admin-styled 500, prefix routing, the body
// caps, and the store-configured gate.
func (app *App) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	capture := &pageWriter{ResponseWriter: writer}
	defer func() {
		if recovered := recover(); recovered != nil {
			// The panic value is never logged: it can carry request data.
			app.logger.Error("admin request panicked", "method", request.Method, "path", request.URL.Path)
			if !capture.written() {
				app.render(capture, request, http.StatusInternalServerError, "error", pageData{
					Title:   "Internal error",
					Message: "The admin interface hit an internal error.",
				})
			}
		}
	}()

	app.setSecurityHeaders(capture)
	app.serve(capture, request)
}

// serve routes one request. Static assets are served before the store gate so
// the "store not configured" page itself stays styled; everything else needs a
// configured store, then the per-route body cap, then the mux.
func (app *App) serve(writer http.ResponseWriter, request *http.Request) {
	relative, ok := app.relativePath(request.URL.Path)
	if !ok {
		app.renderNotFound(writer, request)
		return
	}
	request.URL.Path = relative

	if strings.HasPrefix(relative, "/static/") &&
		(request.Method == http.MethodGet || request.Method == http.MethodHead) {
		app.static.ServeHTTP(writer, request)
		return
	}
	if app.storeDisabled() {
		app.renderStoreNotConfigured(writer, request)
		return
	}
	if !app.capBody(writer, request) {
		return
	}
	app.mux.ServeHTTP(writer, request)
}

// relativePath strips the mount prefix. The exact prefix is the dashboard; a
// path outside it is not ours. The root mount ("") owns every path.
func (app *App) relativePath(path string) (string, bool) {
	if app.prefix == "" {
		return path, strings.HasPrefix(path, "/")
	}
	if path == app.prefix {
		return "/", true
	}
	if strings.HasPrefix(path, app.prefix+"/") {
		return strings.TrimPrefix(path, app.prefix), true
	}
	return "", false
}

// path builds an absolute URL path under the mount prefix.
func (app *App) path(relative string) string {
	return app.prefix + relative
}

// storeDisabled reports whether this deployment has no database: a nil store
// or the NoopStore of an empty db_path (value or pointer form). The admin
// surface then renders the "store not configured" 503 instead of failing on
// the first query.
func (app *App) storeDisabled() bool {
	if app.store == nil {
		return true
	}
	switch app.store.(type) {
	case store.NoopStore, *store.NoopStore:
		return true
	default:
		return false
	}
}

// currentConfig returns the live configuration snapshot, or nil when the app
// was built without an accessor.
func (app *App) currentConfig() *appconfig.Config {
	if app.config == nil {
		return nil
	}
	return app.config()
}

// Authenticate reports whether the request carries a valid admin session
// cookie. It is the read-only check the CLI surface's /metrics gate consumes
// (blueprint 3.9): it never refreshes the session or writes cookies.
func (app *App) Authenticate(request *http.Request) bool {
	if app.storeDisabled() {
		return false
	}
	_, err := app.sessions.Validate(request.Context(), request)
	return err == nil
}

// SetSessionTTL replaces the live admin session lifetime. The reload path
// calls it after a validated configuration swap, so
// admin.session_ttl_hours applies without a restart (D22).
func (app *App) SetSessionTTL(ttl time.Duration) {
	app.sessions.SetTTL(ttl)
}

// SessionTTL reports the effective admin session lifetime.
func (app *App) SessionTTL() time.Duration {
	return app.sessions.TTL()
}

// ---- rendering ----

// render executes one named template with the shared payload.
func (app *App) render(writer http.ResponseWriter, request *http.Request, status int, name string, data pageData) {
	data.Prefix = app.prefix
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	if err := app.templates.ExecuteTemplate(writer, name, data); err != nil {
		app.logger.Error("admin template render failed", "template", name, "error", err, "path", request.URL.Path)
	}
}

// renderError renders the generic admin-styled error page.
func (app *App) renderError(writer http.ResponseWriter, request *http.Request, status int, title, message string) {
	app.render(writer, request, status, "error", pageData{Title: title, Message: message})
}

// renderNotFound is the admin-styled 404 for unknown paths inside the prefix.
func (app *App) renderNotFound(writer http.ResponseWriter, request *http.Request) {
	app.renderError(writer, request, http.StatusNotFound, "Not found", "No such admin page.")
}

// renderStoreNotConfigured is the P3-01/P3-04 disabled-admin page.
func (app *App) renderStoreNotConfigured(writer http.ResponseWriter, request *http.Request) {
	app.renderError(writer, request, http.StatusServiceUnavailable,
		"Store not configured",
		"The admin interface is disabled: this deployment has no database. Set db_path in the configuration and restart.")
}

// internalError logs the cause and renders the generic 500 page. The cause
// never reaches the page.
func (app *App) internalError(writer http.ResponseWriter, request *http.Request, err error) {
	app.logger.Error("admin request failed", "error", err, "method", request.Method, "path", request.URL.Path)
	app.renderError(writer, request, http.StatusInternalServerError,
		"Internal error", "The admin interface hit an internal error.")
}

// baseData builds the shared authenticated payload for one page: the session's
// CSRF token and the user's display name.
func (app *App) baseData(request *http.Request, session store.AdminSession, title string) (pageData, error) {
	data := pageData{
		Title:         title,
		Version:       app.version,
		Authenticated: true,
		CSRFToken:     session.CSRFToken,
	}
	user, err := app.store.UserByID(request.Context(), session.UserID)
	if err != nil {
		return data, err
	}
	data.Username = user.Username
	return data, nil
}

// ---- handlers ----

// getLogin renders the sign-in form with a pre-login CSRF token (cookie +
// hidden field). An already-authenticated visitor is sent to the dashboard.
func (app *App) getLogin(writer http.ResponseWriter, request *http.Request) {
	if _, err := app.sessions.Validate(request.Context(), request); err == nil {
		http.Redirect(writer, request, app.path("/"), http.StatusFound)
		return
	}
	token, err := EnsureAnonymousCSRF(writer, request, app.secureCookies)
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	app.render(writer, request, http.StatusOK, "login", pageData{
		Title:     "Sign in",
		CSRFToken: token,
	})
}

// postLogin runs the D19 guard ladder and verifies the password. The 4 KiB
// body cap (DEV-3) was already applied by capBody before routing; the order
// here is pre-login CSRF, rate limits, then Argon2id under the concurrency cap.
// dummyPHC is the fixed password record the unknown-username login path
// verifies against, so a miss costs the same Argon2id work as a hit (L5). It is
// derived once and then re-verified per attempt (the verification is the cost
// being equalized, not the record).
var dummyPHC = sync.OnceValue(func() string {
	phc, err := HashPassword("goatuin-login-timing-equalizer")
	if err != nil {
		// Unreachable with the package's own parameters; an empty record makes
		// VerifyPassword fail closed (fast), never accept.
		return ""
	}
	return phc
})

func (app *App) postLogin(writer http.ResponseWriter, request *http.Request) {
	ip := ClientIP(request)
	if err := ValidateAnonymousCSRF(request); err != nil {
		// A CSRF-rejected POST still counts against the per-IP login budget
		// (D19: every login POST, regardless of outcome), but it never
		// reaches a password derivation.
		if rejection := app.guard.RecordAttempt(ip); rejection != nil {
			app.renderRejection(writer, request, rejection)
			return
		}
		app.csrfError(writer, request, err)
		return
	}

	username := strings.TrimSpace(request.PostFormValue("username"))
	password := request.PostFormValue("password")

	if rejection := app.guard.CheckRequest(ip, username); rejection != nil {
		app.renderRejection(writer, request, rejection)
		return
	}

	user, err := app.store.UserByUsername(request.Context(), username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// L5: equalize the timing of the unknown-username path. Without
			// this, a miss skips the 64 MiB Argon2id derivation and login
			// latency reveals whether the username exists. The dummy PHC uses
			// the same parameters and runs inside the same concurrency slot;
			// its result is discarded and the response is identical.
			if rejection := app.guard.Run(func() {
				_, _ = VerifyPassword(password, dummyPHC())
			}); rejection != nil {
				app.renderRejection(writer, request, rejection)
				return
			}
			app.guard.RecordFailure(ip, username)
			app.renderLoginFailure(writer, request)
			return
		}
		app.internalError(writer, request, err)
		return
	}

	var (
		verified  bool
		verifyErr error
	)
	if rejection := app.guard.Run(func() {
		verified, verifyErr = VerifyPassword(password, user.PasswordPHC)
	}); rejection != nil {
		app.renderRejection(writer, request, rejection)
		return
	}
	if verifyErr != nil || !verified {
		app.guard.RecordFailure(ip, username)
		app.renderLoginFailure(writer, request)
		return
	}

	if _, err := app.sessions.Login(request.Context(), writer, request, user.ID); err != nil {
		app.internalError(writer, request, err)
		return
	}
	http.Redirect(writer, request, app.path("/"), http.StatusSeeOther)
}

// renderLoginFailure re-renders the sign-in form with a generic error (never
// distinguishing unknown user from wrong password).
func (app *App) renderLoginFailure(writer http.ResponseWriter, request *http.Request) {
	token, err := EnsureAnonymousCSRF(writer, request, app.secureCookies)
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	app.render(writer, request, http.StatusUnauthorized, "login", pageData{
		Title:     "Sign in",
		CSRFToken: token,
		Error:     "Invalid username or password.",
	})
}

// postLogout deletes the session row and expires the cookies. It is reached
// only through requireSession, which already validated the session CSRF pair.
func (app *App) postLogout(writer http.ResponseWriter, request *http.Request, _ store.AdminSession) {
	if err := app.sessions.Logout(request.Context(), writer, request); err != nil {
		app.internalError(writer, request, err)
		return
	}
	http.Redirect(writer, request, app.path("/login"), http.StatusSeeOther)
}

// notFound is the mux catch-all: unknown paths and wrong methods inside the
// prefix get the admin-styled 404 (no 405s).
func (app *App) notFound(writer http.ResponseWriter, request *http.Request) {
	app.renderNotFound(writer, request)
}
