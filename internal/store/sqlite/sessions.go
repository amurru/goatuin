package sqlite

// Admin session rows (store.AdminSessions). The session token is stored
// hashed; lookups by cookie go through SessionByTokenHash.

import (
	"context"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// CreateSession inserts one session row.
func (s *Store) CreateSession(ctx context.Context, session store.AdminSession) (store.AdminSession, error) {
	defer s.observeWrite(time.Now())
	if session.CreatedAt.IsZero() {
		session.CreatedAt = s.now()
	}
	_, err := s.write.ExecContext(ctx,
		`INSERT INTO admin_sessions (id, user_id, token_hash, created_at, expires_at, csrf_token, user_agent)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		session.ID, session.UserID, session.TokenHash,
		millis(session.CreatedAt), millis(session.ExpiresAt),
		session.CSRFToken, session.UserAgent,
	)
	if err != nil {
		return store.AdminSession{}, wrap("create session", err)
	}
	return session, nil
}

// GetSession loads one session by ID.
func (s *Store) GetSession(ctx context.Context, id string) (store.AdminSession, error) {
	return s.scanSession(ctx,
		`SELECT id, user_id, token_hash, created_at, expires_at, csrf_token, user_agent
		 FROM admin_sessions WHERE id = ?`, id)
}

// SessionByTokenHash loads one session by the SHA-256 hash of its cookie
// token - the authentication lookup.
func (s *Store) SessionByTokenHash(ctx context.Context, tokenHash string) (store.AdminSession, error) {
	return s.scanSession(ctx,
		`SELECT id, user_id, token_hash, created_at, expires_at, csrf_token, user_agent
		 FROM admin_sessions WHERE token_hash = ?`, tokenHash)
}

// scanSession runs a single-row session query.
func (s *Store) scanSession(ctx context.Context, query string, argument any) (store.AdminSession, error) {
	var (
		session              store.AdminSession
		createdAt, expiresAt int64
	)
	err := s.read.QueryRowContext(ctx, query, argument).Scan(
		&session.ID, &session.UserID, &session.TokenHash,
		&createdAt, &expiresAt, &session.CSRFToken, &session.UserAgent,
	)
	if err != nil {
		return store.AdminSession{}, wrap("session", err)
	}
	session.CreatedAt = fromMillis(createdAt)
	session.ExpiresAt = fromMillis(expiresAt)
	return session, nil
}

// DeleteSession removes one session (logout).
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	defer s.observeWrite(time.Now())
	if _, err := s.write.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id = ?`, id); err != nil {
		return wrap("delete session", err)
	}
	return nil
}

// TouchSession extends one session's expiry in a single UPDATE (the sliding
// refresh). An unknown ID reports ErrNotFound; the row is otherwise unchanged
// so a transient failure can never log the admin out.
func (s *Store) TouchSession(ctx context.Context, id string, expiresAt time.Time) error {
	defer s.observeWrite(time.Now())
	result, err := s.write.ExecContext(ctx,
		`UPDATE admin_sessions SET expires_at = ? WHERE id = ?`, millis(expiresAt), id)
	if err != nil {
		return wrap("touch session", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return wrap("touch session", err)
	}
	if affected == 0 {
		return wrap("touch session", store.ErrNotFound)
	}
	return nil
}

// DeleteExpiredSessions removes every session expired at now and reports how
// many rows went away.
func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	defer s.observeWrite(time.Now())
	result, err := s.write.ExecContext(ctx,
		`DELETE FROM admin_sessions WHERE expires_at <= ?`, millis(now))
	if err != nil {
		return 0, wrap("delete expired sessions", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, wrap("delete expired sessions", err)
	}
	return deleted, nil
}
