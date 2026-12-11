package admin

// Dashboard (P3-05): version and build identity, uptime, the active
// configuration generation, a redacted configuration summary, the model
// catalog with reachability, today's request counts, and the restart-required
// indicator.
//
// Nothing on this page renders a secret value or a header value: secrets show
// their kind and reference (`set (env:VAR)`, `set (cmd)`, `unset`) and every
// configured header shows only its name plus set/unset (D15). The page is
// therefore safe even for a header whose value is a literal credential the
// config editor's masker cannot see - it never assumes a header is a
// template.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// probeTimeout is the blueprint's per-endpoint reachability budget.
	probeTimeout = 2 * time.Second
	// probeCacheTTL is how long one reachability answer is reused.
	probeCacheTTL = 60 * time.Second
)

// configEntry is one name + state row of the configuration summary. State is
// always a classification (`set`, `unset`, or a secret's redacted form), never
// a value.
type configEntry struct {
	Name  string
	State string
}

// dashboardModel is one model catalog row.
type dashboardModel struct {
	Alias        string
	DisplayName  string
	Protocol     string
	Endpoint     string
	KeyState     string
	Headers      []configEntry
	Reachability string // up, down, or unknown
}

// dashboardView is the P3-05 template payload.
type dashboardView struct {
	Uptime    string
	GoVersion string
	Platform  string
	Revision  string

	ConfigLoadedAt time.Time
	ConfigPath     string
	Endpoint       string
	Port           int
	DefaultModel   string
	AdminPrefix    string
	DBPath         string
	Secrets        []configEntry
	Headers        []configEntry

	Models []dashboardModel

	RequestsToday int64
	FailuresToday int64

	RestartRequired []string
}

// reachabilityEntry is one cached probe answer.
type reachabilityEntry struct {
	up        bool
	checkedAt time.Time
}

// reachabilityCache remembers probe answers for probeCacheTTL. It is safe for
// concurrent page renders; a stale entry is re-probed outside the lock (two
// racing renders may probe twice, which is harmless).
type reachabilityCache struct {
	mu      sync.Mutex
	entries map[string]reachabilityEntry
}

func newReachabilityCache() *reachabilityCache {
	return &reachabilityCache{entries: make(map[string]reachabilityEntry)}
}

// check returns the cached answer for endpoint, or probes it and caches the
// result. now is the app clock so tests can age entries.
func (cache *reachabilityCache) check(ctx context.Context, client *http.Client, endpoint string, now time.Time) bool {
	cache.mu.Lock()
	entry, ok := cache.entries[endpoint]
	cache.mu.Unlock()
	if ok && now.Sub(entry.checkedAt) < probeCacheTTL {
		return entry.up
	}

	up := probeEndpoint(ctx, client, endpoint)
	cache.mu.Lock()
	cache.entries[endpoint] = reachabilityEntry{up: up, checkedAt: now}
	cache.mu.Unlock()
	return up
}

// probeEndpoint issues one lightweight OPTIONS request. Any HTTP answer means
// the endpoint is reachable; a transport error (refused, timeout) means it is
// not. Redirects are not followed: a 3xx is already an answer.
func probeEndpoint(ctx context.Context, client *http.Client, endpoint string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodOptions, endpoint, nil)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return true
}

// getDashboard renders the P3-05 page.
func (app *App) getDashboard(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Dashboard")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	now := app.now()
	adminPrefix := app.prefix
	if adminPrefix == "" {
		adminPrefix = "/"
	}
	view := &dashboardView{
		Uptime:      formatUptime(now.Sub(app.startedAt)),
		GoVersion:   runtime.Version(),
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		Revision:    app.revisionOrBuildInfo(),
		AdminPrefix: adminPrefix,
	}

	if cfg := app.currentConfig(); cfg != nil {
		app.fillDashboardConfig(view, cfg, request.Context(), now)
	}

	counts, err := store.CountRequestsSince(request.Context(), app.store, startOfDay(now))
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	view.RequestsToday = counts.Total
	view.FailuresToday = counts.Failed

	requests, err := app.store.ListRecent(request.Context(), store.RequestFilter{Limit: 5})
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	conversations, err := app.store.ListConversations(request.Context())
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	data.Dashboard = view
	data.Requests = requests
	data.ConversationCount = len(conversations)
	app.render(writer, request, http.StatusOK, "dashboard", data)
}

// fillDashboardConfig adds the active generation and the redacted summary.
func (app *App) fillDashboardConfig(view *dashboardView, cfg *appconfig.Config, ctx context.Context, now time.Time) {
	scrubber := observability.NewScrubber(configSecretValues(cfg)...)

	view.ConfigLoadedAt = cfg.LoadedAt
	view.ConfigPath = cfg.SourcePath
	view.Endpoint = displayEndpoint(cfg.Endpoint, scrubber)
	view.Port = cfg.Port
	view.DefaultModel = cfg.DefaultModel
	view.DBPath = cfg.DBPath
	view.RestartRequired = append([]string(nil), cfg.RestartOnlyChanged...)

	view.Secrets = []configEntry{
		{Name: "api_key", State: cfg.APIKey.String()},
		{Name: "auth_token", State: cfg.AuthToken.String()},
		{Name: "web_tools.web_search_provider", State: string(cfg.WebTools.EffectiveSearchProvider())},
		{Name: "web_tools.brave_api_key", State: cfg.WebTools.BraveAPIKey.String()},
		{Name: "web_tools.firecrawl_api_key", State: cfg.WebTools.FirecrawlAPIKey.String()},
		{Name: "web_tools.exa_api_key", State: cfg.WebTools.ExaAPIKey.String()},
		{Name: "web_tools.tavily_api_key", State: cfg.WebTools.TavilyAPIKey.String()},
		{Name: "web_tools.searxng_url", State: setState(cfg.WebTools.SearxngURL != "")},
	}
	view.Headers = headerEntries(cfg.Request.Headers)

	for _, model := range cfg.Models {
		view.Models = append(view.Models, dashboardModel{
			Alias:        model.Alias,
			DisplayName:  model.Name,
			Protocol:     string(model.Protocol),
			Endpoint:     displayEndpoint(model.Endpoint, scrubber),
			KeyState:     model.APIKey.String(),
			Headers:      headerEntries(model.Headers),
			Reachability: app.reachabilityState(ctx, model.Endpoint, now),
		})
	}
}

// reachabilityState probes one endpoint (through the 60s cache).
func (app *App) reachabilityState(ctx context.Context, endpoint string, now time.Time) string {
	if endpoint == "" {
		return "unknown"
	}
	if app.reachability.check(ctx, app.probeClient, endpoint, now) {
		return "up"
	}
	return "down"
}

// configSecretValues collects every resolved secret plus the D15 literal-header
// heuristic hits, so the shared DEV-4 scrubber removes them from any free-form
// text the page renders (the endpoint URLs). It is the same set the logger and
// inspector use at load and reload.
func configSecretValues(cfg *appconfig.Config) []string {
	values := appconfig.ResolvedSecretValues(cfg)
	return append(values, appconfig.HeaderHeuristicValues(cfg)...)
}

// headerEntries renders header names only: a header value is never displayed,
// it is classified as set or unset (D15).
func headerEntries(headers []openaiendpoint.Header) []configEntry {
	entries := make([]configEntry, 0, len(headers))
	for _, header := range headers {
		state := "unset"
		if strings.TrimSpace(header.Value) != "" {
			state = "set"
		}
		entries = append(entries, configEntry{Name: header.Name, State: state})
	}
	return entries
}

// displayEndpoint renders a model base URL safely: userinfo is dropped (it
// could carry a password) and the configured secrets are scrubbed from the
// remaining text.
func displayEndpoint(endpoint string, scrubber *observability.Scrubber) string {
	parsed, err := url.Parse(endpoint)
	if err == nil && parsed.User != nil {
		parsed.User = nil
		endpoint = parsed.String()
	}
	if scrubber != nil {
		endpoint = scrubber.Redact(endpoint)
	}
	return endpoint
}

// startOfDay is midnight UTC of now's day, the dashboard's "today" boundary
// (the store buckets days in UTC).
func startOfDay(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
}

// formatUptime renders a process age compactly, second precision.
func formatUptime(age time.Duration) string {
	if age < 0 {
		age = 0
	}
	age = age.Truncate(time.Second)
	days := int(age / (24 * time.Hour))
	age -= time.Duration(days) * 24 * time.Hour
	hours := int(age / time.Hour)
	age -= time.Duration(hours) * time.Hour
	minutes := int(age / time.Minute)
	seconds := int((age - time.Duration(minutes)*time.Minute) / time.Second)

	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

// revisionOrBuildInfo prefers the revision injected at build time and falls
// back to the VCS stamp Go embeds in the binary.
func (app *App) revisionOrBuildInfo() string {
	if app.revision != "" {
		return app.revision
	}
	return buildRevision()
}

// buildRevision extracts the VCS revision the binary was built from, when the
// build carries one (release builds do; `go run` and tests usually do not).
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "-"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			return setting.Value
		}
	}
	return "-"
}

// setState renders the configured/unconfigured state of a non-secret config
// value (never the value itself).
func setState(set bool) string {
	if set {
		return "set"
	}
	return "unset"
}
