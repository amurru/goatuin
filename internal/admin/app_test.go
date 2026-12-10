package admin

// Admin HTTP shell tests (P3-04 acceptance): the session redirect, both body
// caps (2 MiB / 4 KiB), every page rendering against seeded store data, CSRF
// pass/fail after login and on the login form itself, logout, the
// store-not-configured page, admin-styled 404/500, security headers, and the
// read-only session check /metrics consumes.
//
// The suite drives the real App over an httptest server with a cookie jar, so
// the session and CSRF cookies are exercised exactly as a browser would.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

const shellTestPassword = "correct horse battery staple"

var (
	shellPasswordOnce sync.Once
	shellPasswordPHC  string
	shellPasswordErr  error
)

// shellTestPasswordPHC hashes the shared test password once per test binary;
// every test seeds its own DB with the same (valid, parameter-agile) record.
func shellTestPasswordPHC(t *testing.T) string {
	t.Helper()
	shellPasswordOnce.Do(func() {
		shellPasswordPHC, shellPasswordErr = HashPassword(shellTestPassword)
	})
	if shellPasswordErr != nil {
		t.Fatalf("HashPassword: %v", shellPasswordErr)
	}
	return shellPasswordPHC
}

// shellEnv is one running admin app over a real SQLite store.
type shellEnv struct {
	app    *App
	store  store.Store
	server *httptest.Server
	client *http.Client
	user   store.User
}

func discardAdminLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newShellEnv builds the app and serves it on loopback with a cookie jar.
func newShellEnv(t *testing.T, configure func(*AppOptions)) *shellEnv {
	t.Helper()

	st := newAdminStore(t)
	options := AppOptions{
		Store:      st,
		Prefix:     "/admin",
		SessionTTL: time.Hour,
		Logger:     discardAdminLogger(),
		Version:    "test-version",
	}
	if configure != nil {
		configure(&options)
	}
	app, err := NewApp(options)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	server := httptest.NewServer(app)
	t.Cleanup(server.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		// Assert redirects instead of following them; the jar still records
		// every Set-Cookie from the redirect response.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	user, err := st.CreateUser(context.Background(), store.User{
		Username:    "admin",
		PasswordPHC: shellTestPasswordPHC(t),
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	return &shellEnv{app: app, store: st, server: server, client: client, user: user}
}

func (env *shellEnv) do(t *testing.T, request *http.Request) *http.Response {
	t.Helper()
	response, err := env.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	return response
}

func (env *shellEnv) get(t *testing.T, path string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, env.server.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	return env.do(t, request)
}

func (env *shellEnv) postForm(t *testing.T, path string, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, env.server.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return env.do(t, request)
}

// readShellBody drains and closes a response body.
func readShellBody(t *testing.T, response *http.Response) string {
	t.Helper()
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(body)
}

var csrfFieldPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// csrfField extracts the hidden CSRF token from a rendered form.
func csrfField(t *testing.T, body string) string {
	t.Helper()
	match := csrfFieldPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("no csrf_token field in body:\n%s", body)
	}
	return match[1]
}

// login signs the seeded user in through the real form (pre-login CSRF pair
// included) and leaves the session cookies in the jar.
func (env *shellEnv) login(t *testing.T) {
	t.Helper()
	response := env.get(t, "/admin/login")
	token := csrfField(t, readShellBody(t, response))

	response = env.postForm(t, "/admin/login", url.Values{
		"username":   {env.user.Username},
		"password":   {shellTestPassword},
		"csrf_token": {token},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status = %d, want 303 (body:\n%s)", response.StatusCode, body)
	}
	if location := response.Header.Get("Location"); location != "/admin/" {
		t.Fatalf("login Location = %q, want /admin/", location)
	}
}

// sessionCSRF reads the post-login CSRF token from the dashboard's logout form.
func (env *shellEnv) sessionCSRF(t *testing.T) string {
	t.Helper()
	response := env.get(t, "/admin/")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200 (body:\n%s)", response.StatusCode, body)
	}
	return csrfField(t, body)
}

// sessionCookie returns the current goatuin_session cookie from the jar.
func (env *shellEnv) sessionCookie(t *testing.T) *http.Cookie {
	t.Helper()
	serverURL, err := url.Parse(env.server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	for _, cookie := range env.client.Jar.Cookies(serverURL) {
		if cookie.Name == SessionCookieName {
			return cookie
		}
	}
	t.Fatalf("no %s cookie in the jar", SessionCookieName)
	return nil
}

// seedShellRequest inserts one finalized request row.
func seedShellRequest(t *testing.T, st store.Store, traceID, payload string) int64 {
	t.Helper()
	id, err := st.InsertRequest(context.Background(), store.RequestRecord{
		TraceID:        traceID,
		SessionID:      "session-seeded",
		InvocationID:   "invocation-seeded",
		ModelAlias:     "canned",
		ModelID:        "canned-model",
		Protocol:       "chat_completions",
		StartedAt:      time.Now().UTC(),
		RequestPayload: payload,
	})
	if err != nil {
		t.Fatalf("InsertRequest: %v", err)
	}
	if err := st.InsertTurn(context.Background(), store.TurnRecord{
		RequestID: id, Iteration: 1, LlmDurationMs: 12, ToolNames: []string{"web_search"},
		InputTokens: 10, OutputTokens: 4,
	}); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}
	if err := st.FinalizeRequest(context.Background(), id, store.RequestFinal{
		Outcome: "success", DurationMs: 42, ResponsePayload: "seeded response",
	}); err != nil {
		t.Fatalf("FinalizeRequest: %v", err)
	}
	return id
}

func TestNormalizePrefix(t *testing.T) {
	cases := map[string]string{
		"":        "/admin",
		"/admin":  "/admin",
		"/admin/": "/admin",
		"admin":   "/admin",
		"/ops//":  "/ops",
		"/":       "",
		"//":      "",
	}
	for input, want := range cases {
		if got := NormalizePrefix(input); got != want {
			t.Errorf("NormalizePrefix(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestUnauthenticatedAdminPagesRedirectToLogin(t *testing.T) {
	env := newShellEnv(t, nil)

	for _, path := range []string{
		"/admin", "/admin/", "/admin/requests", "/admin/requests/1",
		"/admin/config", "/admin/playground", "/admin/usage",
	} {
		response := env.get(t, path)
		readShellBody(t, response)
		if response.StatusCode != http.StatusFound {
			t.Errorf("GET %s status = %d, want 302", path, response.StatusCode)
			continue
		}
		if location := response.Header.Get("Location"); location != "/admin/login" {
			t.Errorf("GET %s Location = %q, want /admin/login", path, location)
		}
	}
}

func TestLoginFlowAndEveryPageRenders(t *testing.T) {
	env := newShellEnv(t, nil)
	requestID := seedShellRequest(t, env.store, "trace-seeded", "seeded request payload")

	conversation, err := env.store.CreateConversation(context.Background(), "seeded conversation")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := env.store.AppendMessage(context.Background(), store.PlaygroundMessage{
		ConversationID: conversation.ID, Role: "user", Content: "hello from the shell test",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if err := env.store.Insert(context.Background(), store.UsageEvent{
		TS: time.Now().UTC(), ModelAlias: "canned", InputTokens: 10, OutputTokens: 5,
	}); err != nil {
		t.Fatalf("Insert usage: %v", err)
	}

	env.login(t)

	pages := []struct {
		path     string
		contains []string
	}{
		{"/admin/", []string{"Dashboard", "test-version", "Playground conversations"}},
		{"/admin/requests", []string{"Requests", "canned"}},
		{"/admin/requests/" + strconv.FormatInt(requestID, 10), []string{"trace-seeded", "seeded request payload", "web_search"}},
		{"/admin/config", []string{"Configuration", "Save"}},
		{"/admin/playground", []string{"seeded conversation", "hello from the shell test"}},
		{"/admin/usage", []string{"Usage", "canned"}},
	}
	for _, page := range pages {
		response := env.get(t, page.path)
		body := readShellBody(t, response)
		if response.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200 (body:\n%s)", page.path, response.StatusCode, body)
			continue
		}
		if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
			t.Errorf("GET %s Content-Type = %q, want text/html", page.path, contentType)
		}
		for _, needle := range page.contains {
			if !strings.Contains(body, needle) {
				t.Errorf("GET %s body missing %q", page.path, needle)
			}
		}
	}
}

func TestLoginBodyCappedAt4KiB(t *testing.T) {
	env := newShellEnv(t, nil)

	response := env.get(t, "/admin/login")
	token := csrfField(t, readShellBody(t, response))

	oversized := url.Values{
		"username":   {"admin"},
		"password":   {strings.Repeat("x", 5<<10)},
		"csrf_token": {token},
	}
	response = env.postForm(t, "/admin/login", oversized)
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized login status = %d, want 413 (body:\n%s)", response.StatusCode, body)
	}
	if !strings.Contains(body, "Request too large") {
		t.Errorf("413 page missing the admin-styled title: %q", body)
	}

	// DEV-3: the cap is checked before any rate state is touched, so a
	// normal-size login still succeeds right after the rejection.
	response = env.postForm(t, "/admin/login", url.Values{
		"username":   {"admin"},
		"password":   {shellTestPassword},
		"csrf_token": {token},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("normal login after 413 = %d, want 303", response.StatusCode)
	}
}

func TestAdminPostBodyCappedAt2MiB(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)

	request, err := http.NewRequest(http.MethodPost, env.server.URL+"/admin/config",
		strings.NewReader(strings.Repeat("x", int(BodyLimit)+1)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := env.do(t, request)
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized admin POST = %d, want 413 (body:\n%s)", response.StatusCode, body)
	}
	if !strings.Contains(body, "Request too large") {
		t.Errorf("413 page missing the admin-styled title: %q", body)
	}
}

func TestLoginRequiresCSRF(t *testing.T) {
	env := newShellEnv(t, nil)

	response := env.postForm(t, "/admin/login", url.Values{
		"username": {"admin"}, "password": {shellTestPassword},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("login without csrf = %d, want 403 (body:\n%s)", response.StatusCode, body)
	}

	// A token that matches neither cookie nor form is equally rejected.
	response = env.postForm(t, "/admin/login", url.Values{
		"username": {"admin"}, "password": {shellTestPassword}, "csrf_token": {"forged"},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("login with forged csrf = %d, want 403", response.StatusCode)
	}

	// No session was created: the real login still works from scratch.
	env.login(t)
}

func TestLoginWrongPassword(t *testing.T) {
	env := newShellEnv(t, nil)

	response := env.get(t, "/admin/login")
	token := csrfField(t, readShellBody(t, response))

	response = env.postForm(t, "/admin/login", url.Values{
		"username":   {"admin"},
		"password":   {"wrong password"},
		"csrf_token": {token},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d, want 401 (body:\n%s)", response.StatusCode, body)
	}
	if !strings.Contains(body, "Invalid username or password") {
		t.Errorf("failure page does not carry the generic message: %q", body)
	}

	// The failed attempt is recorded but does not block one correct attempt.
	response = env.postForm(t, "/admin/login", url.Values{
		"username":   {"admin"},
		"password":   {shellTestPassword},
		"csrf_token": {token},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("correct login after one failure = %d, want 303", response.StatusCode)
	}
}

func TestPostLoginCSRF(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)

	response := env.postForm(t, "/admin/config", url.Values{"config": {"port = 1"}})
	readShellBody(t, response)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /config without csrf = %d, want 403", response.StatusCode)
	}

	response = env.postForm(t, "/admin/config", url.Values{
		"config": {"port = 1"}, "csrf_token": {"forged"},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /config with forged csrf = %d, want 403", response.StatusCode)
	}

	response = env.postForm(t, "/admin/config", url.Values{
		"config": {"port = 1"}, "csrf_token": {env.sessionCSRF(t)},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("POST /config with valid csrf = %d, want 200 (body:\n%s)", response.StatusCode, body)
	}
	if !strings.Contains(body, "editing is unavailable") {
		t.Errorf("config editor without a config accessor did not report its state: %q", body)
	}
}

func TestLogout(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)
	token := env.sessionCSRF(t)

	response := env.postForm(t, "/admin/logout", url.Values{"csrf_token": {token}})
	readShellBody(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout = %d, want 303", response.StatusCode)
	}
	if location := response.Header.Get("Location"); location != "/admin/login" {
		t.Fatalf("logout Location = %q, want /admin/login", location)
	}

	response = env.get(t, "/admin/")
	readShellBody(t, response)
	if response.StatusCode != http.StatusFound {
		t.Fatalf("dashboard after logout = %d, want 302 to login", response.StatusCode)
	}
}

func TestStoreNotConfiguredPage(t *testing.T) {
	app, err := NewApp(AppOptions{
		Store:  store.NewNoop(),
		Prefix: "/admin",
		Logger: discardAdminLogger(),
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("noop-store login = %d, want 503 (body:\n%s)", recorder.Code, body)
	}
	if !strings.Contains(strings.ToLower(body), "store not configured") {
		t.Errorf("503 page does not say the store is not configured: %q", body)
	}

	// Static assets stay reachable so the disabled page itself is styled.
	request = httptest.NewRequest(http.MethodGet, "/admin/static/admin.css", nil)
	recorder = httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("static asset with noop store = %d, want 200", recorder.Code)
	}
}

// TestStoreDisabledMatchesBothNoopForms: a future caller passing a pointer to
// NoopStore must get the same "store not configured" gate as the value.
func TestStoreDisabledMatchesBothNoopForms(t *testing.T) {
	for name, st := range map[string]store.Store{
		"value":   store.NewNoop(),
		"pointer": &store.NoopStore{},
	} {
		app, err := NewApp(AppOptions{Store: st, Prefix: "/admin", Logger: discardAdminLogger()})
		if err != nil {
			t.Fatalf("%s: NewApp: %v", name, err)
		}
		if !app.storeDisabled() {
			t.Errorf("%s NoopStore: storeDisabled() = false, want true", name)
		}
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin/login", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s NoopStore: login = %d, want 503", name, recorder.Code)
		}
	}
}

// TestLoginCSRFRejectionConsumesIPBudget: CSRF-rejected login POSTs still count
// against D19's per-IP aggregate, so they cannot be sent without bound.
func TestLoginCSRFRejectionConsumesIPBudget(t *testing.T) {
	env := newShellEnv(t, nil)
	// The GET issues the anonymous CSRF cookie; the POSTs below send a
	// mismatching hidden field.
	readShellBody(t, env.get(t, "/admin/login"))

	for attempt := 1; attempt <= DefaultIPLimit; attempt++ {
		response := env.postForm(t, "/admin/login", url.Values{
			"username": {"admin"}, "password": {shellTestPassword}, "csrf_token": {"forged"},
		})
		readShellBody(t, response)
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("CSRF-rejected POST %d = %d, want 403", attempt, response.StatusCode)
		}
	}
	response := env.postForm(t, "/admin/login", url.Values{
		"username": {"admin"}, "password": {shellTestPassword}, "csrf_token": {"forged"},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("POST %d = %d, want 429 once the IP budget is spent", DefaultIPLimit+1, response.StatusCode)
	}
	if header := response.Header.Get("Retry-After"); header == "" {
		t.Error("429 response carries no Retry-After")
	}
}

func TestUnknownAdminPathIsStyled404(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)

	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/admin/nope"},
		{http.MethodGet, "/admin/logout"}, // wrong method: no 405, a 404 page
		{http.MethodPost, "/admin/requests"},
	} {
		var response *http.Response
		if request.method == http.MethodGet {
			response = env.get(t, request.path)
		} else {
			response = env.postForm(t, request.path, nil)
		}
		body := readShellBody(t, response)
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 (body:\n%s)", request.method, request.path, response.StatusCode, body)
			continue
		}
		if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
			t.Errorf("%s %s Content-Type = %q, want admin HTML", request.method, request.path, contentType)
		}
		if !strings.Contains(body, `class="topbar"`) {
			t.Errorf("%s %s is not the admin-styled page (no topbar):\n%s", request.method, request.path, body)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	env := newShellEnv(t, nil)

	responses := []*http.Response{
		env.get(t, "/admin/login"),
		env.get(t, "/admin/outside-nothing"), // 404
	}
	env.login(t)
	responses = append(responses, env.get(t, "/admin/"))
	for _, response := range responses {
		readShellBody(t, response)
		if got := response.Header.Get("Content-Security-Policy"); got != contentSecurityPolicy {
			t.Errorf("CSP = %q, want %q", got, contentSecurityPolicy)
		}
		if got := response.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := response.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("X-Frame-Options = %q, want DENY", got)
		}
	}
}

func TestStaticAssetServed(t *testing.T) {
	env := newShellEnv(t, nil)

	response := env.get(t, "/admin/static/admin.css")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("static asset = %d, want 200", response.StatusCode)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/css") {
		t.Errorf("static asset Content-Type = %q, want text/css", contentType)
	}
	if !strings.Contains(body, ".topbar") {
		t.Errorf("static asset body does not look like the admin stylesheet")
	}
}

func TestTemplateInjectionRendersEscaped(t *testing.T) {
	env := newShellEnv(t, nil)

	malicious := `<script>alert("injected")</script>`
	requestID := seedShellRequest(t, env.store, "trace-seeded", malicious)
	conversation, err := env.store.CreateConversation(context.Background(), "title "+malicious)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := env.store.AppendMessage(context.Background(), store.PlaygroundMessage{
		ConversationID: conversation.ID, Role: "user", Content: "content " + malicious,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	env.login(t)

	for _, path := range []string{"/admin/playground", "/admin/requests/" + strconv.FormatInt(requestID, 10)} {
		response := env.get(t, path)
		body := readShellBody(t, response)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, response.StatusCode)
		}
		if strings.Contains(body, malicious) {
			t.Errorf("GET %s rendered the injected script unescaped", path)
		}
		if !strings.Contains(body, "&lt;script&gt;") {
			t.Errorf("GET %s did not render the escaped form", path)
		}
	}
}

// panickingStore embeds a nil Store and overrides just the calls the request
// path makes before the seeded panic.
type panickingStore struct {
	store.Store
	session store.AdminSession
}

func (fake panickingStore) SessionByTokenHash(context.Context, string) (store.AdminSession, error) {
	return fake.session, nil
}

func (fake panickingStore) UserByID(context.Context, int64) (store.User, error) {
	return store.User{ID: 1, Username: "admin"}, nil
}

func (fake panickingStore) ListRecent(context.Context, store.RequestFilter) ([]store.RequestSummary, error) {
	panic("seeded panic")
}

func TestPanicRendersAdmin500(t *testing.T) {
	fake := panickingStore{session: store.AdminSession{
		ID: "session", UserID: 1, CSRFToken: "csrf",
		// Far past half the default TTL so authentication does not try to
		// slide (and thus hit an unimplemented method).
		ExpiresAt: time.Now().Add(200 * time.Hour),
	}}
	app, err := NewApp(AppOptions{
		Store:  fake,
		Prefix: "/admin",
		Logger: discardAdminLogger(),
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/admin/requests", nil)
	request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "token"})
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)

	body := recorder.Body.String()
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("panic response = %d, want 500 (body:\n%s)", recorder.Code, body)
	}
	if !strings.Contains(body, "Internal error") {
		t.Errorf("500 page is not admin-styled: %q", body)
	}
	if strings.Contains(body, "seeded panic") {
		t.Errorf("panic detail leaked into the page: %q", body)
	}
}

func TestAuthenticateForMetrics(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)
	sessionCookie := env.sessionCookie(t)

	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if env.app.Authenticate(request) {
		t.Fatal("Authenticate without a cookie = true")
	}

	request = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sessionCookie.Value})
	if !env.app.Authenticate(request) {
		t.Fatal("Authenticate with a live session = false")
	}

	// Logging out kills the server-side row: the old cookie stops working.
	logout := env.postForm(t, "/admin/logout", url.Values{"csrf_token": {env.sessionCSRF(t)}})
	readShellBody(t, logout)
	if env.app.Authenticate(request) {
		t.Fatal("Authenticate with a logged-out cookie = true")
	}
}

func TestRootPrefixMount(t *testing.T) {
	st := newAdminStore(t)
	app, err := NewApp(AppOptions{Store: st, Prefix: "/", Logger: discardAdminLogger()})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/login", nil)
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK {
		t.Fatalf("root-mounted GET /login = %d, want 200", recorder.Code)
	}
	if !strings.Contains(body, `action="/login"`) {
		t.Errorf("root-mounted login form action is not /login:\n%s", body)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	recorder = httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusFound || recorder.Header().Get("Location") != "/login" {
		t.Fatalf("root-mounted GET / = %d %q, want 302 /login", recorder.Code, recorder.Header().Get("Location"))
	}
}
