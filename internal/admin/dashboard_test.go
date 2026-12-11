package admin

// Dashboard tests (P3-05 acceptance): build identity and uptime, the active
// config generation, secret and header redaction (including a literal secret
// planted in a non-template header value), env/cmd secret marking, model
// reachability with its 60s cache, today's store counts, and the
// restart-required indicator after a refused restart-only change.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	providertransport "github.com/amurru/goatuin/internal/provider/transport"
	"github.com/amurru/goatuin/internal/store"
)

// minimalDashboardConfig is a valid config: one model, no secrets.
const minimalDashboardConfig = `
endpoint = "http://127.0.0.1:1/v1"
[[models]]
alias = "fast"
name = "Fast Model"
model = "fast-model"
`

// loadDashboardConfig validates TOML in memory.
func loadDashboardConfig(t *testing.T, body string) *appconfig.Config {
	t.Helper()
	cfg, err := appconfig.LoadBytes([]byte(body))
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	return cfg
}

// modelRow extracts one model table row from the dashboard body.
func modelRow(t *testing.T, body, alias string) string {
	t.Helper()
	marker := `data-model="` + alias + `"`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("no row for model %q in body:\n%s", alias, body)
	}
	end := strings.Index(body[start:], "</tr>")
	if end < 0 {
		t.Fatalf("unterminated row for model %q", alias)
	}
	return body[start : start+end]
}

func TestDashboardShowsBuildUptimeAndConfigGeneration(t *testing.T) {
	clock := newFakeClock(time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC))
	startedAt := clock.Now().Add(-2*time.Hour - 30*time.Minute)

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(minimalDashboardConfig), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := appconfig.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	holder := appconfig.NewHolder(cfg)

	env := newShellEnv(t, func(options *AppOptions) {
		options.Now = clock.Now
		options.StartedAt = startedAt
		options.Config = holder.Current
	})
	env.login(t)

	response := env.get(t, "/admin/")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d, want 200", response.StatusCode)
	}

	for _, needle := range []string{
		"test-version",               // build version
		"2h 30m 0s",                  // uptime from the injected start time
		path,                         // active config source path
		timefmtForTest(cfg.LoadedAt), // active generation load time
		"fast",                       // model alias
		"Fast Model",                 // display name
		"Requests today",             // store counts section
		"Failures today",
		"Playground conversations",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("dashboard body missing %q", needle)
		}
	}
	if strings.Contains(body, "Restart required") {
		t.Error("restart indicator shown for a boot config")
	}
}

// timefmtForTest mirrors the template's timefmt helper.
func timefmtForTest(value time.Time) string {
	return value.UTC().Format("2006-01-02 15:04:05 UTC")
}

func TestDashboardRedactsSecretsAndHeaderValues(t *testing.T) {
	const (
		poisonedAPIKey = "sk-poisoned-global-0123456789"
		poisonedHeader = "sk-live-planted-header-secret"
		poisonedModel  = "sk-poisoned-model-key"
		poisonedBrave  = "brave-poisoned-key"
		poisonedAuth   = "poisoned-auth-token"
	)

	cfg := loadDashboardConfig(t, `
endpoint = "http://127.0.0.1:1/v1?key=`+poisonedAPIKey+`"
api_key = "`+poisonedAPIKey+`"
auth_token = "`+poisonedAuth+`"
[web_tools]
brave_api_key = "`+poisonedBrave+`"
[request.headers]
Authorization = "Bearer {{api_key}}"
X-Custom = "Bearer `+poisonedHeader+`"
X-Title = "benign-title-value"
X-Empty = ""
[[models]]
alias = "fast"
model = "fast-model"
api_key = "`+poisonedModel+`"
`)
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	response := env.get(t, "/admin/")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d, want 200", response.StatusCode)
	}

	for _, poisoned := range []string{
		poisonedAPIKey, poisonedHeader, poisonedModel, poisonedBrave, poisonedAuth,
		"benign-title-value", // header values are never rendered, even harmless ones
	} {
		if strings.Contains(body, poisoned) {
			t.Errorf("dashboard leaked %q", poisoned)
		}
	}

	// The header names are shown with a set/unset classification.
	if !strings.Contains(body, "<code>Authorization</code>") {
		t.Error("dashboard does not name the Authorization header")
	}
	if !strings.Contains(body, "<td>set</td>") {
		t.Error("dashboard does not mark a configured header as set")
	}
	if !strings.Contains(body, "<code>X-Empty</code>") {
		t.Error("dashboard does not name the empty header")
	}
	if !strings.Contains(body, "<td>unset</td>") {
		t.Error("dashboard does not mark an empty header as unset")
	}

	// The endpoint is shown with the planted key scrubbed out of its query.
	if strings.Contains(body, "key="+poisonedAPIKey) {
		t.Error("dashboard rendered the endpoint query with the API key intact")
	}
}

func TestDashboardMarksEnvCmdAndUnsetSecrets(t *testing.T) {
	t.Setenv("GOATUIN_TEST_API_KEY", "env-secret-value")
	cfg := loadDashboardConfig(t, `
endpoint = "http://127.0.0.1:1/v1"
api_key = { env = "GOATUIN_TEST_API_KEY" }
auth_token = { cmd = { run = "echo", args = ["cmd-secret-value"] } }
[[models]]
alias = "fast"
model = "fast-model"
`)
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	for _, needle := range []string{
		"set (env:GOATUIN_TEST_API_KEY)",
		"set (cmd)",
		"unset", // web tool keys are not configured
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("dashboard body missing %q", needle)
		}
	}
	for _, value := range []string{"env-secret-value", "cmd-secret-value"} {
		if strings.Contains(body, value) {
			t.Errorf("dashboard leaked secret value %q", value)
		}
	}
}

func TestDashboardReachabilityUpDownAndCache(t *testing.T) {
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		writer.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	// A closed loopback port refuses instantly: deterministic "down".
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedURL := "http://" + listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}

	cfg := loadDashboardConfig(t, `
endpoint = "`+upstream.URL+`/v1"
[[models]]
alias = "fast"
model = "fast-model"
endpoint = "`+upstream.URL+`/v1"
[[models]]
alias = "slow"
model = "slow-model"
endpoint = "`+closedURL+`/v1"
`)
	clock := newFakeClock(time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC))
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Now = clock.Now
		options.Config = holder.Current
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	if row := modelRow(t, body, "fast"); !strings.Contains(row, ">up<") {
		t.Errorf("reachable endpoint not reported up:\n%s", row)
	}
	if row := modelRow(t, body, "slow"); !strings.Contains(row, ">down<") {
		t.Errorf("refused endpoint not reported down:\n%s", row)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("probe hits = %d, want 1", got)
	}

	// Within the 60s TTL the cached answer is served without a new probe.
	readShellBody(t, env.get(t, "/admin/"))
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("probe hits within TTL = %d, want 1 (cached)", got)
	}

	// Past the TTL the endpoint is probed again.
	clock.Advance(61 * time.Second)
	readShellBody(t, env.get(t, "/admin/"))
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("probe hits after TTL = %d, want 2", got)
	}
}

func TestDashboardDefaultProbeTimeout(t *testing.T) {
	app, err := NewApp(AppOptions{Store: store.NewNoop(), Logger: discardAdminLogger()})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	if app.probeClient.Timeout != 2*time.Second {
		t.Fatalf("probe timeout = %v, want 2s", app.probeClient.Timeout)
	}
}

// TestDashboardDefaultProbeClientIsGuarded: the default probe dials through the
// P1-12 guarded transport, never follows redirects, and an injected client is
// cloned (with the redirect policy forced) rather than mutated.
func TestDashboardDefaultProbeClientIsGuarded(t *testing.T) {
	app, err := NewApp(AppOptions{Store: store.NewNoop(), Logger: discardAdminLogger()})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	if app.probeClient.CheckRedirect == nil {
		t.Fatal("default probe client follows redirects")
	}
	request := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	if err := app.probeClient.CheckRedirect(request, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}
	if app.probeClient.Transport == nil || app.probeClient.Transport == http.DefaultTransport {
		t.Fatal("default probe client is not using the guarded transport")
	}

	injected := &http.Client{}
	second, err := NewApp(AppOptions{
		Store: store.NewNoop(), Logger: discardAdminLogger(), ProbeClient: injected,
	})
	if err != nil {
		t.Fatalf("NewApp with injected client: %v", err)
	}
	if injected.CheckRedirect != nil {
		t.Error("NewApp mutated the caller's client")
	}
	if second.probeClient == injected {
		t.Error("injected client was used directly, want a clone")
	}
	if second.probeClient.CheckRedirect == nil {
		t.Error("injected client kept a redirect policy")
	}
}

// TestDashboardProbeDoesNotFollowRedirects: a 302 is already an answer, so the
// redirect target must see zero requests.
func TestDashboardProbeDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		writer.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	cfg := loadDashboardConfig(t, `
endpoint = "`+redirector.URL+`/v1"
[[models]]
alias = "fast"
model = "fast-model"
`)
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	if row := modelRow(t, body, "fast"); !strings.Contains(row, ">up<") {
		t.Errorf("302 endpoint not reported up:\n%s", row)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target hits = %d, want 0 (redirects must not be followed)", hits)
	}
}

// recordingResolver records every host the guarded dialer resolves.
type recordingResolver struct {
	mu      sync.Mutex
	lookups []string
}

func (resolver *recordingResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	resolver.mu.Lock()
	resolver.lookups = append(resolver.lookups, host)
	resolver.mu.Unlock()
	return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
}

// TestDashboardProbeLinkLocalRedirectIsNeverDialed: even a redirect aimed at a
// metadata address is never resolved or dialed, because the probe client does
// not follow redirects at all.
func TestDashboardProbeLinkLocalRedirectIsNeverDialed(t *testing.T) {
	redirector := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, "http://metadata.invalid/latest/meta-data/", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	resolver := &recordingResolver{}
	probe := &http.Client{
		Transport: providertransport.NewTransport(resolver),
		Timeout:   probeTimeout,
	}
	cfg := loadDashboardConfig(t, `
endpoint = "`+redirector.URL+`/v1"
[[models]]
alias = "fast"
model = "fast-model"
`)
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
		options.ProbeClient = probe
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	if row := modelRow(t, body, "fast"); !strings.Contains(row, ">up<") {
		t.Errorf("302 endpoint not reported up:\n%s", row)
	}
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	for _, host := range resolver.lookups {
		if host == "metadata.invalid" {
			t.Fatalf("link-local redirect target was resolved (then dialed): %v", resolver.lookups)
		}
	}
}

// TestDashboardScrubsHeaderHeuristicValues: the dashboard scrubber is the same
// DEV-4 set as the logger's - resolved secrets plus D15 heuristic header hits -
// so a literal credential planted in a header cannot leak through an endpoint.
func TestDashboardScrubsHeaderHeuristicValues(t *testing.T) {
	const planted = "sk-literal-header-credential-123456"
	cfg := loadDashboardConfig(t, `
endpoint = "http://127.0.0.1:1/v1?planted=`+planted+`"
[request.headers]
X-Custom = "`+planted+`"
[[models]]
alias = "fast"
model = "fast-model"
`)
	holder := appconfig.NewHolder(cfg)
	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	if strings.Contains(body, planted) {
		t.Errorf("dashboard leaked the heuristic header value %q", planted)
	}
}

func TestDashboardRestartRequiredIndicator(t *testing.T) {
	baseConfig := strings.Replace(minimalDashboardConfig, "\n[[models]]", "\nport = 7000\n[[models]]", 1)
	base := loadDashboardConfig(t, baseConfig)
	holder := appconfig.NewHolder(base)

	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/"))
	if strings.Contains(body, "Restart required") {
		t.Fatal("restart indicator shown before any restart-only change")
	}

	// The running port differs in the new file: the shared reload path refuses
	// it and leaves it pending on the returned config (P3-08/D22).
	changed := strings.Replace(baseConfig, "port = 7000", "port = 7001", 1)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	result, err := appconfig.Reload(path, base)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if result.Config.Port != 7000 {
		t.Fatalf("reload applied the restart-only port: %d", result.Config.Port)
	}
	if len(result.Summary.PendingRestartOnly) != 1 || result.Summary.PendingRestartOnly[0] != "port" {
		t.Fatalf("pending restart-only = %v, want [port]", result.Summary.PendingRestartOnly)
	}
	holder.Swap(result.Config)

	body = readShellBody(t, env.get(t, "/admin/"))
	if !strings.Contains(body, "Restart required") {
		t.Fatal("restart indicator missing after a refused port change")
	}
	if !strings.Contains(body, "<code>port</code>") {
		t.Errorf("restart indicator does not name port:\n%s", body)
	}
}

// TestDashboardLogFormatRestartIndicator: a format change cannot be applied to
// the boot handler, so the dashboard names it as restart-required (M4).
func TestDashboardLogFormatRestartIndicator(t *testing.T) {
	base := loadDashboardConfig(t, minimalDashboardConfig+"\n[log]\nformat = \"json\"\n")
	holder := appconfig.NewHolder(base)

	env := newShellEnv(t, func(options *AppOptions) {
		options.Config = holder.Current
	})
	env.login(t)

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(minimalDashboardConfig+"\n[log]\nformat = \"text\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	result, err := appconfig.Reload(path, base)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if result.Config.Log.Format != "json" {
		t.Fatalf("reload applied the format: %q", result.Config.Log.Format)
	}
	holder.Swap(result.Config)

	body := readShellBody(t, env.get(t, "/admin/"))
	if !strings.Contains(body, "Restart required") {
		t.Fatal("restart indicator missing after a refused format change")
	}
	if !strings.Contains(body, "<code>log.format</code>") {
		t.Errorf("restart indicator does not name log.format:\n%s", body)
	}
}

func TestDashboardTodayCounts(t *testing.T) {
	clock := newFakeClock(time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC))
	env := newShellEnv(t, func(options *AppOptions) {
		options.Now = clock.Now
	})
	env.login(t)

	today := clock.Now()
	yesterday := today.AddDate(0, 0, -1)
	seed := func(outcome string, started time.Time) {
		t.Helper()
		id, err := env.store.InsertRequest(context.Background(), store.RequestRecord{
			TraceID: "trace", SessionID: "session", InvocationID: "invocation",
			ModelAlias: "fast", ModelID: "fast-model", Protocol: "chat_completions",
			StartedAt: started,
		})
		if err != nil {
			t.Fatalf("InsertRequest: %v", err)
		}
		if err := env.store.FinalizeRequest(context.Background(), id, store.RequestFinal{Outcome: outcome}); err != nil {
			t.Fatalf("FinalizeRequest: %v", err)
		}
	}
	seed("failed", yesterday)
	seed("success", today.Add(-2*time.Hour))
	seed("failed", today.Add(-3*time.Hour))
	seed("cancelled", today.Add(-4*time.Hour))
	seed("success", today.Add(-time.Hour))

	body := readShellBody(t, env.get(t, "/admin/"))
	if !strings.Contains(body, `data-count="requests-today">4<`) {
		t.Errorf("requests today not 4:\n%s", body)
	}
	if !strings.Contains(body, `data-count="failures-today">2<`) {
		t.Errorf("failures today not 2 (failed + cancelled):\n%s", body)
	}
}

func TestFormatUptime(t *testing.T) {
	cases := map[time.Duration]string{
		5 * time.Second:  "5s",
		90 * time.Second: "1m 30s",
		2*time.Hour + 3*time.Minute + 4*time.Second: "2h 3m 4s",
		49*time.Hour + 5*time.Minute:                "2d 1h 5m",
		-time.Minute:                                "0s",
	}
	for input, want := range cases {
		if got := formatUptime(input); got != want {
			t.Errorf("formatUptime(%v) = %q, want %q", input, got, want)
		}
	}
}

// The injected revision wins over Go's embedded VCS stamp; an empty injection
// keeps the build-info fallback, so local `go build` checkouts still show one.
func TestRevisionOrBuildInfo(t *testing.T) {
	if got := (&App{revision: "deadbeef"}).revisionOrBuildInfo(); got != "deadbeef" {
		t.Errorf("injected revision = %q, want deadbeef", got)
	}
	if got := (&App{}).revisionOrBuildInfo(); got != buildRevision() {
		t.Errorf("fallback revision = %q, want buildRevision() %q", got, buildRevision())
	}
}
