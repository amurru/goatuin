package admin

// CSRF protection for the admin surface (P3-03).
//
// The token is a 256-bit random value delivered twice: as the goatuin_csrf
// cookie and as a hidden form field (CSRFFormField). Every non-GET admin route
// must present both. Authenticated routes compare both against the token stored
// on the session row; the pre-login routes (login itself) use a stateless
// double-submit token tied to the anonymous cookie, since no session exists yet.
// All comparisons are constant-time and every failure is a 403 (ErrCSRF).

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// CSRFCookieName is the CSRF cookie the browser echoes back.
	CSRFCookieName = "goatuin_csrf"
	// CSRFFormField is the hidden field every admin form embeds.
	CSRFFormField = "csrf_token"
	// csrfTokenBytes is the token entropy (256 bits).
	csrfTokenBytes = 32
)

var (
	// ErrCSRF marks a missing or mismatching CSRF pair; handlers answer 403.
	ErrCSRF = errors.New("admin: csrf token mismatch")
	// ErrBodyTooLarge marks a form body that exceeded the route's cap while
	// parsing; handlers answer 413.
	ErrBodyTooLarge = errors.New("admin: request body too large")
)

// newToken returns size random bytes from random, base64url-encoded without
// padding. Entropy failures are returned, never papered over.
func newToken(random io.Reader, size int) (string, error) {
	raw := make([]byte, size)
	if _, err := io.ReadFull(random, raw); err != nil {
		return "", fmt.Errorf("admin: generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// SetCSRFCookie delivers token as the goatuin_csrf cookie. A maxAge of 0 makes
// it a browser-session cookie (the pre-login token); a positive maxAge ties it
// to the session lifetime. The cookie is deliberately not HttpOnly: the admin's
// static JavaScript must be able to echo it on fetch-based POSTs while the
// session cookie stays HttpOnly.
func SetCSRFCookie(w http.ResponseWriter, r *http.Request, token string, secureCookies bool, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookies || r.TLS != nil,
	})
}

// ClearCSRFCookie expires the CSRF cookie.
func ClearCSRFCookie(w http.ResponseWriter, r *http.Request, secureCookies bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookies || r.TLS != nil,
	})
}

// EnsureAnonymousCSRF returns the pre-login CSRF token, issuing the cookie
// when the request carries none. It is the token GET /login renders into the
// login form.
func EnsureAnonymousCSRF(w http.ResponseWriter, r *http.Request, secureCookies bool) (string, error) {
	if cookie, err := r.Cookie(CSRFCookieName); err == nil && cookie.Value != "" {
		return cookie.Value, nil
	}
	token, err := newToken(rand.Reader, csrfTokenBytes)
	if err != nil {
		return "", err
	}
	SetCSRFCookie(w, r, token, secureCookies, 0)
	return token, nil
}

// ValidateAnonymousCSRF checks the pre-login double-submit pair: the cookie
// and the hidden form field must be present and equal.
func ValidateAnonymousCSRF(r *http.Request) error {
	cookie, err := csrfCookie(r)
	if err != nil {
		return err
	}
	field, err := csrfFormValue(r)
	if err != nil {
		return err
	}
	if !constantTimeEqual(cookie, field) {
		return ErrCSRF
	}
	return nil
}

// ValidateSessionCSRF checks an authenticated request: both the cookie and the
// hidden form field must carry the token stored on the session. Both halves are
// always compared (no early return) and combined without branching.
func ValidateSessionCSRF(r *http.Request, sessionToken string) error {
	if sessionToken == "" {
		return ErrCSRF
	}
	cookie, err := csrfCookie(r)
	if err != nil {
		return err
	}
	field, err := csrfFormValue(r)
	if err != nil {
		return err
	}
	cookieMatch := subtle.ConstantTimeCompare([]byte(cookie), []byte(sessionToken))
	fieldMatch := subtle.ConstantTimeCompare([]byte(field), []byte(sessionToken))
	if cookieMatch&fieldMatch != 1 {
		return ErrCSRF
	}
	return nil
}

// constantTimeEqual compares two strings without leaking the first differing
// byte. Length differences are not secret here (tokens are fixed-size).
func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// csrfCookie reads the CSRF cookie, mapping absence to ErrCSRF.
func csrfCookie(r *http.Request) (string, error) {
	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil || cookie.Value == "" {
		return "", ErrCSRF
	}
	return cookie.Value, nil
}

// csrfFormValue parses the form and reads the hidden field. A body over the
// route cap is ErrBodyTooLarge (413), not a CSRF failure.
func csrfFormValue(r *http.Request) (string, error) {
	if err := r.ParseForm(); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return "", ErrBodyTooLarge
		}
		return "", err
	}
	value := r.PostFormValue(CSRFFormField)
	if value == "" {
		return "", ErrCSRF
	}
	return value, nil
}
