package admin

// Admin login sessions (P3-03).
//
// The browser holds a 256-bit random bearer token in the goatuin_session
// cookie; the database stores only its SHA-256 hash, so a leaked database
// cannot be replayed as sessions. Rows expire after the configured TTL
// (session_ttl_hours, default 168h) and slide forward on use. Login always
// rotates: a token that existed before authentication is deleted, which kills
// session fixation. Logout deletes the row and expires the cookies.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amurru/goatuin/internal/protocol/uuid"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// SessionCookieName is the admin session cookie.
	SessionCookieName = "goatuin_session"
	// DefaultSessionTTL is the blueprint default (session_ttl_hours = 168).
	DefaultSessionTTL = 168 * time.Hour
	// sessionTokenBytes is the cookie token entropy (256 bits).
	sessionTokenBytes = 32
)

var (
	// ErrNoSession means the request carried no usable session cookie
	// (missing, unknown, or already deleted).
	ErrNoSession = errors.New("admin: no session")
	// ErrSessionExpired means the session row existed but its expiry passed;
	// the row has been deleted.
	ErrSessionExpired = errors.New("admin: session expired")
)

// SessionOptions configures a SessionManager. Zero values select the
// blueprint defaults: 168h TTL, wall clock, crypto/rand.
type SessionOptions struct {
	// TTL is the session lifetime (config admin.session_ttl_hours).
	TTL time.Duration
	// SecureCookies forces the Secure cookie flag even without TLS - the
	// "configured secure_cookies" case of the spec (reverse proxies terminate
	// TLS, so r.TLS is nil while the browser sees https).
	SecureCookies bool
	// Now is the clock (tests inject one).
	Now func() time.Time
	// Random is the entropy source (tests inject failures).
	Random io.Reader
}

// sessionToucher is the optional atomic-slide capability of the store's
// AdminSessions port. When the port implements it, a sliding refresh is one
// UPDATE of expires_at instead of DELETE + INSERT, so a transient insert
// failure cannot log the admin out. store.AdminSessions does not declare it
// yet; the type assertion keeps the delete+create fallback until it does.
type sessionToucher interface {
	TouchSession(ctx context.Context, id string, expiresAt time.Time) error
}

// SessionManager creates, resolves, refreshes, and destroys admin sessions.
// It is safe for concurrent use.
type SessionManager struct {
	sessions      store.AdminSessions
	secureCookies bool
	now           func() time.Time
	random        io.Reader

	// ttl is the live session lifetime in nanoseconds (D22: the key is
	// reloadable). SetTTL updates it atomically; every read (login expiry,
	// sliding threshold, cookie Max-Age) goes through TTL().
	ttl atomic.Int64

	// refreshMu serializes sliding refreshes and logins: a refresh replaces
	// or extends the row, and two concurrent refreshes of one session would
	// otherwise collide on the unique token hash.
	refreshMu sync.Mutex
}

// NewSessionManager builds a manager over the store's session port.
func NewSessionManager(sessions store.AdminSessions, options SessionOptions) *SessionManager {
	manager := &SessionManager{
		sessions:      sessions,
		secureCookies: options.SecureCookies,
		now:           options.Now,
		random:        options.Random,
	}
	manager.SetTTL(options.TTL)
	if manager.now == nil {
		manager.now = func() time.Time { return time.Now().UTC() }
	}
	if manager.random == nil {
		manager.random = rand.Reader
	}
	return manager
}

// TTL reports the effective session lifetime.
func (manager *SessionManager) TTL() time.Duration {
	return time.Duration(manager.ttl.Load())
}

// SetTTL replaces the session lifetime atomically: new logins, the sliding
// refresh threshold, refreshed expiries, and cookie Max-Age all read it. The
// admin reload path calls it when admin.session_ttl_hours changes (D22). A
// non-positive value restores the blueprint default.
func (manager *SessionManager) SetTTL(ttl time.Duration) {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	manager.ttl.Store(int64(ttl))
}

// TokenHash returns the stored form of a cookie token: hex SHA-256.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Login authenticates userID: any session already presented by the request is
// deleted first (fixation rotation), then a fresh session with a fresh token
// and CSRF token is created and its cookies written.
func (manager *SessionManager) Login(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) (store.AdminSession, error) {
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()

	// Session fixation: any token presented before authentication is dead.
	// A missing cookie is fine; a store error is not papered over.
	existing, err := manager.sessionFromRequest(ctx, r)
	switch {
	case err == nil:
		if deleteErr := manager.sessions.DeleteSession(ctx, existing.ID); deleteErr != nil {
			return store.AdminSession{}, deleteErr
		}
	case !errors.Is(err, ErrNoSession):
		return store.AdminSession{}, err
	}

	token, err := newToken(manager.random, sessionTokenBytes)
	if err != nil {
		return store.AdminSession{}, err
	}
	csrfToken, err := newToken(manager.random, csrfTokenBytes)
	if err != nil {
		return store.AdminSession{}, err
	}

	now := manager.now()
	session := store.AdminSession{
		ID:        uuid.Generate(),
		UserID:    userID,
		TokenHash: TokenHash(token),
		CreatedAt: now,
		ExpiresAt: now.Add(manager.TTL()),
		CSRFToken: csrfToken,
		UserAgent: r.UserAgent(),
	}
	created, err := manager.sessions.CreateSession(ctx, session)
	if err != nil {
		return store.AdminSession{}, err
	}
	manager.setCookies(w, r, created, token)
	return created, nil
}

// Authenticate resolves the session cookie for the request. Expired sessions
// are deleted and reported as ErrSessionExpired. A session past half its TTL is
// slid forward to a full TTL, row and cookie both, so an active admin never
// logs out mid-use.
func (manager *SessionManager) Authenticate(ctx context.Context, w http.ResponseWriter, r *http.Request) (store.AdminSession, error) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return store.AdminSession{}, ErrNoSession
	}
	session, err := manager.sessions.SessionByTokenHash(ctx, TokenHash(cookie.Value))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AdminSession{}, ErrNoSession
		}
		return store.AdminSession{}, err
	}

	now := manager.now()
	if !session.ExpiresAt.After(now) {
		_ = manager.sessions.DeleteSession(ctx, session.ID)
		manager.clearCookies(w, r)
		return store.AdminSession{}, ErrSessionExpired
	}
	if session.ExpiresAt.Sub(now) >= manager.TTL()/2 {
		return session, nil
	}

	// Sliding refresh. Re-read under the lock: a concurrent logout or refresh
	// may have changed the row since the unlocked lookup above.
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()

	current, err := manager.sessions.GetSession(ctx, session.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AdminSession{}, ErrNoSession
		}
		return store.AdminSession{}, err
	}
	now = manager.now()
	if !current.ExpiresAt.After(now) {
		_ = manager.sessions.DeleteSession(ctx, current.ID)
		manager.clearCookies(w, r)
		return store.AdminSession{}, ErrSessionExpired
	}
	if current.ExpiresAt.Sub(now) >= manager.TTL()/2 {
		return current, nil
	}

	refreshed := current
	refreshed.ExpiresAt = now.Add(manager.TTL())
	// Prefer the atomic UPDATE when the port offers it (L4): delete+create
	// leaves a window where a failed insert logs the user out.
	if toucher, ok := manager.sessions.(sessionToucher); ok {
		if err := toucher.TouchSession(ctx, current.ID, refreshed.ExpiresAt); err != nil {
			return store.AdminSession{}, fmt.Errorf("admin: refresh session: %w", err)
		}
	} else {
		if err := manager.sessions.DeleteSession(ctx, current.ID); err != nil {
			return store.AdminSession{}, fmt.Errorf("admin: refresh session: %w", err)
		}
		created, err := manager.sessions.CreateSession(ctx, refreshed)
		if err != nil {
			return store.AdminSession{}, fmt.Errorf("admin: refresh session: %w", err)
		}
		refreshed = created
	}
	manager.setCookies(w, r, refreshed, cookie.Value)
	return refreshed, nil
}

// Validate resolves the request's session without refreshing it or writing
// cookies. Non-page surfaces that only need a yes/no answer (/metrics) use it
// so a scrape cannot mutate session state.
func (manager *SessionManager) Validate(ctx context.Context, r *http.Request) (store.AdminSession, error) {
	session, err := manager.sessionFromRequest(ctx, r)
	if err != nil {
		return store.AdminSession{}, err
	}
	if !session.ExpiresAt.After(manager.now()) {
		return store.AdminSession{}, ErrSessionExpired
	}
	return session, nil
}

// Logout deletes the request's session row (when present) and expires the
// cookies. It is idempotent: no cookie is a successful logout.
func (manager *SessionManager) Logout(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()

	session, err := manager.sessionFromRequest(ctx, r)
	switch {
	case err == nil:
		if deleteErr := manager.sessions.DeleteSession(ctx, session.ID); deleteErr != nil {
			return deleteErr
		}
	case !errors.Is(err, ErrNoSession):
		return err
	}
	manager.clearCookies(w, r)
	return nil
}

// DeleteExpired removes every expired session and reports how many rows went.
// The admin shell can call it at boot or on a timer.
func (manager *SessionManager) DeleteExpired(ctx context.Context) (int64, error) {
	return manager.sessions.DeleteExpiredSessions(ctx, manager.now())
}

// sessionFromRequest loads the session named by the request cookie.
func (manager *SessionManager) sessionFromRequest(ctx context.Context, r *http.Request) (store.AdminSession, error) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return store.AdminSession{}, ErrNoSession
	}
	session, err := manager.sessions.SessionByTokenHash(ctx, TokenHash(cookie.Value))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AdminSession{}, ErrNoSession
		}
		return store.AdminSession{}, err
	}
	return session, nil
}

// setCookies writes the session cookie (HttpOnly) and the matching CSRF
// cookie. SameSite=Lax keeps the cookies off cross-site POSTs; Secure is set
// on TLS or when the operator configured secure_cookies.
func (manager *SessionManager) setCookies(w http.ResponseWriter, r *http.Request, session store.AdminSession, token string) {
	maxAge := int(manager.TTL() / time.Second)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		Expires:  session.ExpiresAt,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   manager.secureCookies || r.TLS != nil,
	})
	SetCSRFCookie(w, r, session.CSRFToken, manager.secureCookies, maxAge)
}

// clearCookies expires both cookies.
func (manager *SessionManager) clearCookies(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   manager.secureCookies || r.TLS != nil,
	})
	ClearCSRFCookie(w, r, manager.secureCookies)
}
