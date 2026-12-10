package admin

// CSRF tests (P3-03 acceptance): a POST without the token pair is 403-shaped
// (ErrCSRF), with both halves matching it passes, for session-bound and
// pre-login (anonymous double-submit) tokens alike.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// csrfRequest builds a form POST carrying the given cookie and hidden field.
// Empty strings omit that half.
func csrfRequest(cookieValue, fieldValue string) *http.Request {
	form := url.Values{}
	if fieldValue != "" {
		form.Set(CSRFFormField, fieldValue)
	}
	request := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookieValue != "" {
		request.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: cookieValue})
	}
	return request
}

func TestValidateSessionCSRF(t *testing.T) {
	const sessionToken = "session-bound-csrf-token"

	if err := ValidateSessionCSRF(csrfRequest(sessionToken, sessionToken), sessionToken); err != nil {
		t.Fatalf("matching pair rejected: %v", err)
	}

	cases := map[string]struct {
		request      *http.Request
		sessionToken string
	}{
		"missing cookie":  {csrfRequest("", sessionToken), sessionToken},
		"missing field":   {csrfRequest(sessionToken, ""), sessionToken},
		"wrong cookie":    {csrfRequest("other", sessionToken), sessionToken},
		"wrong field":     {csrfRequest(sessionToken, "other"), sessionToken},
		"empty session":   {csrfRequest(sessionToken, sessionToken), ""},
		"no token at all": {csrfRequest("", ""), sessionToken},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateSessionCSRF(testCase.request, testCase.sessionToken); !errors.Is(err, ErrCSRF) {
				t.Fatalf("ValidateSessionCSRF = %v, want ErrCSRF", err)
			}
		})
	}
}

func TestValidateAnonymousCSRF(t *testing.T) {
	const token = "anonymous-double-submit-token"

	if err := ValidateAnonymousCSRF(csrfRequest(token, token)); err != nil {
		t.Fatalf("matching pair rejected: %v", err)
	}
	if err := ValidateAnonymousCSRF(csrfRequest(token, "other")); !errors.Is(err, ErrCSRF) {
		t.Fatalf("mismatching pair = %v, want ErrCSRF", err)
	}
	if err := ValidateAnonymousCSRF(csrfRequest("", token)); !errors.Is(err, ErrCSRF) {
		t.Fatalf("missing cookie = %v, want ErrCSRF", err)
	}
	if err := ValidateAnonymousCSRF(csrfRequest(token, "")); !errors.Is(err, ErrCSRF) {
		t.Fatalf("missing field = %v, want ErrCSRF", err)
	}
}

func TestEnsureAnonymousCSRF(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	recorder := httptest.NewRecorder()

	token, err := EnsureAnonymousCSRF(recorder, request, false)
	if err != nil {
		t.Fatalf("EnsureAnonymousCSRF: %v", err)
	}
	if token == "" {
		t.Fatal("EnsureAnonymousCSRF returned an empty token")
	}
	cookie := cookieNamed(t, recorder.Result().Cookies(), CSRFCookieName)
	if cookie.Value != token {
		t.Errorf("cookie = %q, want %q", cookie.Value, token)
	}
	if cookie.MaxAge != 0 {
		t.Errorf("anonymous csrf cookie MaxAge = %d, want 0 (browser session)", cookie.MaxAge)
	}

	// The same token comes back while the cookie is present.
	request.AddCookie(cookie)
	again, err := EnsureAnonymousCSRF(httptest.NewRecorder(), request, false)
	if err != nil {
		t.Fatalf("EnsureAnonymousCSRF(again): %v", err)
	}
	if again != token {
		t.Errorf("second token = %q, want the existing %q", again, token)
	}
}

func TestSetCSRFCookieSecure(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	recorder := httptest.NewRecorder()
	SetCSRFCookie(recorder, request, "token", true, 60)
	cookie := cookieNamed(t, recorder.Result().Cookies(), CSRFCookieName)
	if !cookie.Secure {
		t.Error("csrf cookie is not Secure with secure_cookies configured")
	}
	if cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("csrf cookie = %+v, want Path=/ SameSite=Lax", cookie)
	}
}
