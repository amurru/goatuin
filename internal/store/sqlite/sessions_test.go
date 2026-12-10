package sqlite

// Admin session CRUD round-trip (P3-01 acceptance).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// seedUser inserts one admin account for the FK-bound session tests.
func seedUser(t *testing.T, st *Store) store.User {
	t.Helper()
	user, err := st.CreateUser(context.Background(), store.User{Username: "admin", PasswordPHC: "phc"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return user
}

func TestAdminSessionsCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	user := seedUser(t, st)

	now := time.Now().UTC().Truncate(time.Millisecond)
	session := store.AdminSession{
		ID:        "session-1",
		UserID:    user.ID,
		TokenHash: "hash-1",
		CreatedAt: now,
		ExpiresAt: now.Add(time.Hour),
		CSRFToken: "csrf-1",
		UserAgent: "test-agent",
	}
	created, err := st.CreateSession(ctx, session)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if created.ID != session.ID {
		t.Fatalf("CreateSession ID = %q, want %q", created.ID, session.ID)
	}

	byID, err := st.GetSession(ctx, "session-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if byID.UserID != user.ID || byID.CSRFToken != "csrf-1" || byID.UserAgent != "test-agent" {
		t.Fatalf("GetSession = %+v, want %+v", byID, session)
	}
	if !byID.ExpiresAt.Equal(session.ExpiresAt) {
		t.Fatalf("GetSession expires_at = %v, want %v", byID.ExpiresAt, session.ExpiresAt)
	}

	byToken, err := st.SessionByTokenHash(ctx, "hash-1")
	if err != nil {
		t.Fatalf("SessionByTokenHash: %v", err)
	}
	if byToken.ID != session.ID {
		t.Fatalf("SessionByTokenHash ID = %q, want %q", byToken.ID, session.ID)
	}

	if err := st.DeleteSession(ctx, "session-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.GetSession(ctx, "session-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetSession after delete error = %v, want ErrNotFound", err)
	}
}

// TestAdminSessionsTouch pins the sliding-refresh port method: one UPDATE
// extends expires_at without touching any other column, and an unknown ID is
// ErrNotFound.
func TestAdminSessionsTouch(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	user := seedUser(t, st)

	now := time.Now().UTC().Truncate(time.Millisecond)
	session := store.AdminSession{
		ID:        "touch-1",
		UserID:    user.ID,
		TokenHash: "touch-hash",
		CreatedAt: now,
		ExpiresAt: now.Add(time.Hour),
		CSRFToken: "csrf",
		UserAgent: "agent",
	}
	if _, err := st.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	extended := now.Add(3 * time.Hour)
	if err := st.TouchSession(ctx, "touch-1", extended); err != nil {
		t.Fatalf("TouchSession: %v", err)
	}
	got, err := st.GetSession(ctx, "touch-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !got.ExpiresAt.Equal(extended) {
		t.Fatalf("expires_at = %v, want %v", got.ExpiresAt, extended)
	}
	if !got.CreatedAt.Equal(session.CreatedAt) || got.CSRFToken != session.CSRFToken || got.UserAgent != session.UserAgent {
		t.Fatalf("touch changed other columns: %+v", got)
	}

	if err := st.TouchSession(ctx, "missing", extended); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("TouchSession(missing) error = %v, want ErrNotFound", err)
	}
}

func TestAdminSessionsDeleteExpired(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	user := seedUser(t, st)

	now := time.Now().UTC()
	for _, session := range []store.AdminSession{
		{ID: "expired-1", UserID: user.ID, TokenHash: "h1", ExpiresAt: now.Add(-time.Hour)},
		{ID: "expired-2", UserID: user.ID, TokenHash: "h2", ExpiresAt: now.Add(-time.Minute)},
		{ID: "live", UserID: user.ID, TokenHash: "h3", ExpiresAt: now.Add(time.Hour)},
	} {
		session.CreatedAt = now.Add(-2 * time.Hour)
		if _, err := st.CreateSession(ctx, session); err != nil {
			t.Fatalf("CreateSession(%s): %v", session.ID, err)
		}
	}

	deleted, err := st.DeleteExpiredSessions(ctx, now)
	if err != nil {
		t.Fatalf("DeleteExpiredSessions: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("DeleteExpiredSessions = %d, want 2", deleted)
	}
	if _, err := st.GetSession(ctx, "live"); err != nil {
		t.Fatalf("live session was deleted: %v", err)
	}
}

func TestAdminSessionsErrors(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.GetSession(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetSession(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := st.SessionByTokenHash(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SessionByTokenHash(missing) error = %v, want ErrNotFound", err)
	}

	// The user foreign key rejects a session for an unknown user.
	if _, err := st.CreateSession(ctx, store.AdminSession{ID: "orphan", UserID: 99, TokenHash: "h", ExpiresAt: time.Now()}); err == nil {
		t.Fatal("CreateSession with an unknown user succeeded, want a foreign-key error")
	}

	user := seedUser(t, st)
	if _, err := st.CreateSession(ctx, store.AdminSession{ID: "s", UserID: user.ID, TokenHash: "dup", ExpiresAt: time.Now()}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := st.CreateSession(ctx, store.AdminSession{ID: "s2", UserID: user.ID, TokenHash: "dup", ExpiresAt: time.Now()}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate token hash error = %v, want ErrConflict", err)
	}
}
