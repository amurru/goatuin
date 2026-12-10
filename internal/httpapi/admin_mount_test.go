package httpapi

// Admin mount tests (P3-04): the admin handler is mounted at its prefix on the
// same mux while the CLI auth path stays untouched - the admin mount is never
// behind the CLI bearer token and the CLI routes still are.

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func adminEchoHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(writer, "admin:"+request.URL.Path)
	})
}

func TestAdminMountedAtPrefixOutsideCLIAuth(t *testing.T) {
	// auth_token is set: /api/cli/* demands the bearer, /admin never does.
	server := newTestServer(t, NewStaticSource(mustSnapshot(t, serverTestConfigWith(`auth_token = "cli-token"`))), nil, func(options *Options) {
		options.Admin = adminEchoHandler()
		options.AdminPrefix = "/admin"
		options.Models = modelsHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			writer.WriteHeader(http.StatusOK)
		})
	})

	for _, testCase := range []struct{ method, path, want string }{
		{http.MethodGet, "/admin", "admin:/admin"},
		{http.MethodGet, "/admin/", "admin:/admin/"},
		{http.MethodGet, "/admin/login", "admin:/admin/login"},
		{http.MethodPost, "/admin/login", "admin:/admin/login"},
		{http.MethodGet, "/admin/requests/7", "admin:/admin/requests/7"},
	} {
		recorder := perform(server.Handler(), testCase.method, testCase.path, "", nil)
		if recorder.Code != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", testCase.method, testCase.path, recorder.Code)
			continue
		}
		if body := recorder.Body.String(); body != testCase.want {
			t.Errorf("%s %s body = %q, want %q", testCase.method, testCase.path, body, testCase.want)
		}
	}

	// The CLI surface keeps its bearer gate.
	recorder := perform(server.Handler(), http.MethodGet, "/api/cli/models", "", nil)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/cli/models without bearer = %d, want 401", recorder.Code)
	}
	recorder = perform(server.Handler(), http.MethodGet, "/api/cli/models", "", map[string]string{
		"Authorization": "Bearer cli-token",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/cli/models with bearer = %d, want 200", recorder.Code)
	}

	// Non-admin unknown paths keep the CLI 404 JSON.
	recorder = perform(server.Handler(), http.MethodGet, "/elsewhere", "", nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("GET /elsewhere = %d, want 404", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, `"not_found"`) {
		t.Fatalf("GET /elsewhere body = %q, want the CLI not_found JSON", body)
	}
}

func TestAdminRootMountOwnsCatchAll(t *testing.T) {
	server := newTestServer(t, NewStaticSource(mustSnapshot(t, serverTestConfig)), nil, func(options *Options) {
		options.Admin = adminEchoHandler()
		options.AdminPrefix = "/"
	})

	recorder := perform(server.Handler(), http.MethodGet, "/anything", "", nil)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "admin:/anything" {
		t.Fatalf("GET /anything = %d %q, want the root-mounted admin", recorder.Code, recorder.Body.String())
	}

	// The specific routes still win over the root mount.
	recorder = perform(server.Handler(), http.MethodGet, "/healthz", "", nil)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ok" {
		t.Fatalf("GET /healthz = %d %q, want 200 ok", recorder.Code, recorder.Body.String())
	}
}

func TestAdminPrefixCannotShadowReservedRoutes(t *testing.T) {
	_, err := New(Options{
		SnapshotSource: NewStaticSource(mustSnapshot(t, serverTestConfig)),
		Logger:         discardLogger(t),
		Admin:          adminEchoHandler(),
		AdminPrefix:    RouteMetrics,
	})
	if err == nil {
		t.Fatal("New accepted an admin prefix that collides with /metrics")
	}
	if !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("New error = %v, want a conflict message", err)
	}
}

// TestAdminPrefixCannotShadowReservedSubtrees: a prefix that is a path prefix
// of a reserved route is refused too - an admin mount under /api/cli would be
// reached through the CLI bearer gate instead of serving the admin surface.
func TestAdminPrefixCannotShadowReservedSubtrees(t *testing.T) {
	newAt := func(prefix string) error {
		_, err := New(Options{
			SnapshotSource: NewStaticSource(mustSnapshot(t, serverTestConfig)),
			Logger:         discardLogger(t),
			Admin:          adminEchoHandler(),
			AdminPrefix:    prefix,
		})
		return err
	}

	for _, prefix := range []string{
		"/api", "/api/cli", "/api/cli/chat", "/api/cli/models", "/api/cli/ops",
		"/healthz", "/healthz/metrics", "/readyz", "/metrics",
	} {
		err := newAt(prefix)
		if err == nil {
			t.Errorf("New accepted the overlapping admin prefix %q", prefix)
			continue
		}
		if !strings.Contains(err.Error(), "conflicts") {
			t.Errorf("New(%q) error = %v, want a conflict message", prefix, err)
		}
	}

	for _, prefix := range []string{"/admin", "/ops", "/api2", "/healthzz"} {
		if err := newAt(prefix); err != nil {
			t.Errorf("New(%q) error = %v, want no conflict", prefix, err)
		}
	}
	// The root mount owns the catch-all deliberately and stays allowed.
	if err := newAt("/"); err != nil {
		t.Errorf("New(/) error = %v, want the root mount allowed", err)
	}
}
