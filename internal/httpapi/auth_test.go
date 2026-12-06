package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokensEqual(t *testing.T) {
	cases := []struct {
		name      string
		expected  string
		presented string
		want      bool
	}{
		{name: "equal", expected: "s3cret", presented: "s3cret", want: true},
		{name: "different same length", expected: "s3cret", presented: "s3crat", want: false},
		{name: "different length", expected: "s3cret", presented: "s3cret-and-more", want: false},
		{name: "empty both", expected: "", presented: "", want: true},
		{name: "empty one side", expected: "", presented: "x", want: false},
		{name: "case sensitive", expected: "Secret", presented: "secret", want: false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := tokensEqual(testCase.expected, testCase.presented); got != testCase.want {
				t.Fatalf("tokensEqual(%q, %q) = %t, want %t", testCase.expected, testCase.presented, got, testCase.want)
			}
		})
	}
}

func TestBearerTokenMatches(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "exact", header: "Bearer s3cret", want: true},
		{name: "wrong token", header: "Bearer wrong", want: false},
		{name: "missing header", header: "", want: false},
		{name: "wrong scheme", header: "Basic s3cret", want: false},
		{name: "scheme case sensitive", header: "bearer s3cret", want: false},
		{name: "double space", header: "Bearer  s3cret", want: false},
		{name: "trailing token", header: "Bearer s3cret extra", want: false},
		{name: "trailing space", header: "Bearer s3cret ", want: false},
		{name: "no token", header: "Bearer", want: false},
		{name: "prefix only", header: "Bearer ", want: false},
		{name: "leading space", header: " Bearer s3cret", want: false},
		{name: "tab", header: "Bearer s3cret\textra", want: false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := bearerTokenMatches(testCase.header, "s3cret"); got != testCase.want {
				t.Fatalf("bearerTokenMatches(%q) = %t, want %t", testCase.header, got, testCase.want)
			}
		})
	}
}

// TestAuthorizedWithNoConfiguredToken proves the empty configured token is a
// pure passthrough, regardless of what the client sent.
func TestAuthorizedWithNoConfiguredToken(t *testing.T) {
	for _, authorization := range []string{"", "Bearer wrong", "Basic dXNlcjpwYXNz", "Bearer "} {
		request := httptest.NewRequest(http.MethodPost, RouteChat, nil)
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		if !authorized(request, "") {
			t.Fatalf("authorized() = false with no configured token and Authorization %q", authorization)
		}
	}
}

// TestAuthOpenWhenTokenUnset proves the optional token leaves /api/cli/* open.
func TestAuthOpenWhenTokenUnset(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	called := false
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			called = true
			writer.WriteHeader(http.StatusOK)
		})
	})

	recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with no token configured", recorder.Code)
	}
	if !called {
		t.Fatal("chat handler was not called with no token configured")
	}
}

// TestAuthConfiguredToken pins the 401 body and the accept/reject cases for a
// configured bearer token.
func TestAuthConfiguredToken(t *testing.T) {
	const token = "token-secret"
	const wantBody = `{"error":"unauthorized","message":"Invalid or missing bearer token"}`

	source := NewStaticSource(mustSnapshot(t, serverTestConfigWith(`auth_token = "`+token+`"`)))

	cases := []struct {
		name          string
		authorization string
		wantStatus    int
		wantHandler   bool
	}{
		{name: "missing header", wantStatus: http.StatusUnauthorized},
		{name: "wrong token", authorization: "Bearer wrong", wantStatus: http.StatusUnauthorized},
		{name: "wrong scheme", authorization: "Basic " + token, wantStatus: http.StatusUnauthorized},
		{name: "extra space", authorization: "Bearer  " + token, wantStatus: http.StatusUnauthorized},
		{name: "correct token", authorization: "Bearer " + token, wantStatus: http.StatusOK, wantHandler: true},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			called := false
			server := newTestServer(t, source, nil, func(options *Options) {
				options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
					called = true
					writer.WriteHeader(http.StatusOK)
				})
			})

			headers := map[string]string{}
			if testCase.authorization != "" {
				headers["Authorization"] = testCase.authorization
			}
			recorder := perform(server, http.MethodPost, RouteChat, `{}`, headers)

			if recorder.Code != testCase.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.wantStatus)
			}
			if called != testCase.wantHandler {
				t.Fatalf("handler called = %t, want %t", called, testCase.wantHandler)
			}
			if testCase.wantStatus == http.StatusUnauthorized {
				if body := recorder.Body.String(); body != wantBody {
					t.Fatalf("body = %q, want %q", body, wantBody)
				}
			}
		})
	}
}

// TestAuthAppliesByPathPrefixBeforeDispatch pins the reference plug order: the
// auth gate runs for every /api/cli/* path before routing, so wrong-method and
// unknown CLI paths are 401 without a token, while health and the catch-all
// stay outside it.
func TestAuthAppliesByPathPrefixBeforeDispatch(t *testing.T) {
	const token = "token-secret"
	const notFoundBody = `{"error":"not_found","message":"No such route"}`
	const unauthorizedBody = `{"error":"unauthorized","message":"Invalid or missing bearer token"}`

	source := NewStaticSource(mustSnapshot(t, serverTestConfigWith(`auth_token = "`+token+`"`)))
	server := newTestServer(t, source, nil, nil)

	for _, testCase := range []struct {
		name          string
		method        string
		path          string
		authorization string
		wantStatus    int
		wantBody      string
	}{
		{name: "wrong method without token", method: http.MethodGet, path: RouteChat, wantStatus: http.StatusUnauthorized, wantBody: unauthorizedBody},
		{name: "wrong method with token", method: http.MethodGet, path: RouteChat, authorization: "Bearer " + token, wantStatus: http.StatusNotFound, wantBody: notFoundBody},
		{name: "unknown cli path without token", method: http.MethodGet, path: "/api/cli/unknown", wantStatus: http.StatusUnauthorized, wantBody: unauthorizedBody},
		{name: "health without token", method: http.MethodGet, path: RouteHealthz, wantStatus: http.StatusOK},
		{name: "catch-all without token", method: http.MethodGet, path: "/does-not-exist", wantStatus: http.StatusNotFound, wantBody: notFoundBody},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			headers := map[string]string{}
			if testCase.authorization != "" {
				headers["Authorization"] = testCase.authorization
			}
			recorder := perform(server, testCase.method, testCase.path, "", headers)
			if recorder.Code != testCase.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", recorder.Code, testCase.wantStatus, recorder.Body.String())
			}
			if testCase.wantBody != "" {
				if body := recorder.Body.String(); body != testCase.wantBody {
					t.Fatalf("body = %q, want %q", body, testCase.wantBody)
				}
			}
		})
	}
}
