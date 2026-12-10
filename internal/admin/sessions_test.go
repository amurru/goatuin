package admin

// Session tests (P3-03 acceptance): cookie flags, logout deletion, expiry,
// sliding refresh, and fixation rotation. They run against the real SQLite
// store so the assertions cover persistence, not just call shapes.

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
	"github.com/amurru/goatuin/internal/store/sqlite"
)

// fakeClock is a mutex-guarded injectable clock shared by the session and
// guard tests.
type fakeClock struct {
	mu      sync.Mutex
	current time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{current: start}
}

func (clock *fakeClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.current
}

func (clock *fakeClock) Advance(delta time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.current = clock.current.Add(delta)
}

// newAdminStore opens and migrates a fresh SQLite store for one test.
func newAdminStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "admin.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return st
}

// seedAdminUser inserts the account sessions hang off (the schema has a
// foreign key).
func seedAdminUser(t *testing.T, st *sqlite.Store) store.User {
	t.Helper()
	user, err := st.CreateUser(context.Background(), store.User{Username: "admin", PasswordPHC: "phc"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return user
}

// baseTime is millisecond-aligned so SQLite's millisecond timestamps compare
// exactly.
var baseTime = time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

// login runs SessionManager.Login and returns the session and both cookies.
func login(t *testing.T, manager *SessionManager, userID int64, r *http.Request) (store.AdminSession, *http.Cookie, *http.Cookie) {
	t.Helper()
	if r == nil {
		r = httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	}
	recorder := httptest.NewRecorder()
	session, err := manager.Login(context.Background(), recorder, r, userID)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	cookies := recorder.Result().Cookies()
	sessionCookie := cookieNamed(t, cookies, SessionCookieName)
	csrfCookie := cookieNamed(t, cookies, CSRFCookieName)
	return session, sessionCookie, csrfCookie
}

func cookieNamed(t *testing.T, cookies []*http.Cookie, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("cookie %q not set (got %v)", name, cookies)
	return nil
}

// decodeToken decodes a base64url bearer token into its raw bytes.
func decodeToken(token string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(token)
}

// requestWithSession builds a request carrying the session cookie.
func requestWithSession(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	return r
}

func TestLoginStoresHashedTokenAndSetsCookieFlags(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: newFakeClock(baseTime).Now})

	session, sessionCookie, csrfCookie := login(t, manager, user.ID, nil)

	if !sessionCookie.HttpOnly {
		t.Error("session cookie is not HttpOnly")
	}
	if sessionCookie.Path != "/" {
		t.Errorf("session cookie Path = %q, want /", sessionCookie.Path)
	}
	if sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie SameSite = %v, want Lax", sessionCookie.SameSite)
	}
	if sessionCookie.Secure {
		t.Error("session cookie is Secure without TLS or secure_cookies")
	}
	if sessionCookie.Value == "" {
		t.Fatal("session cookie value is empty")
	}
	if decoded, err := decodeToken(sessionCookie.Value); err != nil || len(decoded) != 32 {
		t.Fatalf("session token = %d bytes, %v; want 32 bytes (256 bits)", len(decoded), err)
	}
	if csrfCookie.Value != session.CSRFToken {
		t.Errorf("csrf cookie = %q, want the session token %q", csrfCookie.Value, session.CSRFToken)
	}

	// The raw token is never stored: only its SHA-256 hash is.
	if session.TokenHash != TokenHash(sessionCookie.Value) {
		t.Errorf("stored token hash = %q, want SHA-256 of the cookie", session.TokenHash)
	}
	if session.TokenHash == sessionCookie.Value {
		t.Error("store holds the raw session token")
	}
	stored, err := st.SessionByTokenHash(context.Background(), TokenHash(sessionCookie.Value))
	if err != nil {
		t.Fatalf("SessionByTokenHash: %v", err)
	}
	if stored.ID != session.ID {
		t.Errorf("stored session ID = %q, want %q", stored.ID, session.ID)
	}
}

func TestCookieSecureOnTLSOrConfigured(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)

	t.Run("tls", func(t *testing.T) {
		manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: clock.Now})
		request := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
		request.TLS = &tls.ConnectionState{}
		_, sessionCookie, csrfCookie := login(t, manager, user.ID, request)
		if !sessionCookie.Secure || !csrfCookie.Secure {
			t.Error("cookies are not Secure on a TLS request")
		}
	})

	t.Run("configured secure_cookies", func(t *testing.T) {
		manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, SecureCookies: true, Now: clock.Now})
		request := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
		_, sessionCookie, csrfCookie := login(t, manager, user.ID, request)
		if !sessionCookie.Secure || !csrfCookie.Secure {
			t.Error("cookies are not Secure with secure_cookies configured")
		}
	})
}

func TestLogoutDeletesServerSession(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: newFakeClock(baseTime).Now})
	_, sessionCookie, _ := login(t, manager, user.ID, nil)

	recorder := httptest.NewRecorder()
	if err := manager.Logout(context.Background(), recorder, requestWithSession(sessionCookie.Value)); err != nil {
		t.Fatalf("Logout: %v", err)
	}

	if _, err := st.SessionByTokenHash(context.Background(), TokenHash(sessionCookie.Value)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("session survives logout: %v", err)
	}
	if _, err := manager.Authenticate(context.Background(), httptest.NewRecorder(), requestWithSession(sessionCookie.Value)); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Authenticate after logout = %v, want ErrNoSession", err)
	}
	cleared := cookieNamed(t, recorder.Result().Cookies(), SessionCookieName)
	if cleared.MaxAge >= 0 {
		t.Errorf("logout cookie MaxAge = %d, want negative", cleared.MaxAge)
	}
}

func TestExpiredSessionRejected(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: clock.Now})
	session, sessionCookie, _ := login(t, manager, user.ID, nil)

	clock.Advance(time.Hour + time.Second)
	if _, err := manager.Authenticate(context.Background(), httptest.NewRecorder(), requestWithSession(sessionCookie.Value)); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("Authenticate(expired) = %v, want ErrSessionExpired", err)
	}
	if _, err := st.GetSession(context.Background(), session.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired session row survives: %v", err)
	}
}

func TestAuthenticateSlidesExpiry(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: clock.Now})
	session, sessionCookie, _ := login(t, manager, user.ID, nil)

	// Past half the TTL, a use refreshes the row and re-issues the cookie.
	clock.Advance(31 * time.Minute)
	recorder := httptest.NewRecorder()
	refreshed, err := manager.Authenticate(context.Background(), recorder, requestWithSession(sessionCookie.Value))
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	wantExpiry := baseTime.Add(31*time.Minute + time.Hour)
	if !refreshed.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("refreshed expiry = %v, want %v", refreshed.ExpiresAt, wantExpiry)
	}
	if refreshed.ID != session.ID {
		t.Errorf("refresh changed the session ID to %q", refreshed.ID)
	}
	stored, err := st.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !stored.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("stored expiry = %v, want %v", stored.ExpiresAt, wantExpiry)
	}
	reissued := cookieNamed(t, recorder.Result().Cookies(), SessionCookieName)
	if reissued.Value != sessionCookie.Value {
		t.Error("refresh rotated the cookie token; sliding refresh must keep it")
	}

	// A fresh session is not rewritten on every request.
	recorder = httptest.NewRecorder()
	if _, err := manager.Authenticate(context.Background(), recorder, requestWithSession(sessionCookie.Value)); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if len(recorder.Result().Cookies()) != 0 {
		t.Error("an unrefreshed authentication re-issued cookies")
	}
}

func TestLoginRotatesSessionToken(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: newFakeClock(baseTime).Now})

	_, firstCookie, firstCSRF := login(t, manager, user.ID, nil)
	request := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	request.AddCookie(firstCookie)
	_, secondCookie, secondCSRF := login(t, manager, user.ID, request)

	if firstCookie.Value == secondCookie.Value {
		t.Fatal("login reused the pre-login token (session fixation)")
	}
	if firstCSRF.Value == secondCSRF.Value {
		t.Fatal("login reused the pre-login CSRF token")
	}
	if _, err := st.SessionByTokenHash(context.Background(), TokenHash(firstCookie.Value)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("pre-login session survives login: %v", err)
	}
}

func TestAuthenticateWithoutCookie(t *testing.T) {
	st := newAdminStore(t)
	manager := NewSessionManager(st, SessionOptions{})
	request := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	if _, err := manager.Authenticate(context.Background(), httptest.NewRecorder(), request); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Authenticate(no cookie) = %v, want ErrNoSession", err)
	}
	if _, err := manager.Authenticate(context.Background(), httptest.NewRecorder(), requestWithSession("forged")); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Authenticate(forged cookie) = %v, want ErrNoSession", err)
	}
}

// failingReader proves Login fails closed when entropy is unavailable: no
// session and no cookie.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestLoginFailsClosedWithoutEntropy(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Random: failingReader{}})

	recorder := httptest.NewRecorder()
	if _, err := manager.Login(context.Background(), recorder, httptest.NewRequest(http.MethodPost, "/admin/login", nil), user.ID); err == nil {
		t.Fatal("Login succeeded without entropy")
	}
	if cookies := recorder.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("Login wrote cookies despite failing: %v", cookies)
	}
}

func TestDeleteExpiredSessions(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: clock.Now})
	_, _, _ = login(t, manager, user.ID, nil)

	clock.Advance(2 * time.Hour)
	deleted, err := manager.DeleteExpired(context.Background())
	if err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("DeleteExpired = %d, want 1", deleted)
	}
}

// TestSetTTLUpdatesManagerAndCookie: the TTL is live (D22) - a reload's new
// value drives the login expiry, the sliding threshold, and the cookie Max-Age.
func TestSetTTLUpdatesManagerAndCookie(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)
	manager := NewSessionManager(st, SessionOptions{TTL: time.Hour, Now: clock.Now})

	session, cookie, _ := login(t, manager, user.ID, nil)
	if cookie.MaxAge != 3600 {
		t.Fatalf("cookie MaxAge = %d, want 3600", cookie.MaxAge)
	}
	if !session.ExpiresAt.Equal(baseTime.Add(time.Hour)) {
		t.Fatalf("expiry = %v, want base+1h", session.ExpiresAt)
	}

	manager.SetTTL(2 * time.Hour)
	if got := manager.TTL(); got != 2*time.Hour {
		t.Fatalf("TTL() = %v, want 2h", got)
	}
	session, cookie, _ = login(t, manager, user.ID, nil)
	if cookie.MaxAge != 7200 {
		t.Fatalf("cookie MaxAge after SetTTL = %d, want 7200", cookie.MaxAge)
	}
	if !session.ExpiresAt.Equal(baseTime.Add(2 * time.Hour)) {
		t.Fatalf("expiry after SetTTL = %v, want base+2h", session.ExpiresAt)
	}

	manager.SetTTL(0)
	if got := manager.TTL(); got != DefaultSessionTTL {
		t.Fatalf("TTL() after zero = %v, want the default %v", got, DefaultSessionTTL)
	}
}

// touchSpy records whether a sliding refresh used the atomic UPDATE path (L4).
type touchSpy struct {
	store.AdminSessions
	touched int
	deleted int
	expiry  time.Time
}

func (spy *touchSpy) TouchSession(_ context.Context, _ string, expiresAt time.Time) error {
	spy.touched++
	spy.expiry = expiresAt
	return nil
}

func (spy *touchSpy) DeleteSession(ctx context.Context, id string) error {
	spy.deleted++
	return spy.AdminSessions.DeleteSession(ctx, id)
}

func TestAuthenticateSlidesWithTouchWhenAvailable(t *testing.T) {
	st := newAdminStore(t)
	user := seedAdminUser(t, st)
	clock := newFakeClock(baseTime)
	spy := &touchSpy{AdminSessions: st}
	manager := NewSessionManager(spy, SessionOptions{TTL: time.Hour, Now: clock.Now})
	_, sessionCookie, _ := login(t, manager, user.ID, nil)

	clock.Advance(31 * time.Minute)
	recorder := httptest.NewRecorder()
	refreshed, err := manager.Authenticate(context.Background(), recorder, requestWithSession(sessionCookie.Value))
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if spy.touched != 1 || spy.deleted != 0 {
		t.Fatalf("touch=%d delete=%d, want the UPDATE path only", spy.touched, spy.deleted)
	}
	wantExpiry := baseTime.Add(31*time.Minute + time.Hour)
	if !spy.expiry.Equal(wantExpiry) || !refreshed.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("refreshed expiry = %v (touch %v), want %v", refreshed.ExpiresAt, spy.expiry, wantExpiry)
	}
	if cookie := cookieNamed(t, recorder.Result().Cookies(), SessionCookieName); cookie.MaxAge != 3600 {
		t.Fatalf("refreshed cookie MaxAge = %d, want 3600", cookie.MaxAge)
	}
}
