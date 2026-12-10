package sqlite

// Users CRUD round-trip (P3-01 acceptance).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

func TestUsersCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	created, err := st.CreateUser(ctx, store.User{Username: "admin", PasswordPHC: "phc-1"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if created.ID == 0 {
		t.Fatal("CreateUser returned ID 0")
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("CreateUser timestamps = %v/%v, want set", created.CreatedAt, created.UpdatedAt)
	}

	byName, err := st.UserByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("UserByUsername: %v", err)
	}
	if byName.ID != created.ID || byName.PasswordPHC != "phc-1" {
		t.Fatalf("UserByUsername = %+v, want %+v", byName, created)
	}

	byID, err := st.UserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	if byID.Username != "admin" {
		t.Fatalf("UserByID username = %q, want admin", byID.Username)
	}

	if err := st.UpdatePassword(ctx, created.ID, "phc-2"); err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	updated, err := st.UserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("UserByID after update: %v", err)
	}
	if updated.PasswordPHC != "phc-2" {
		t.Fatalf("password after update = %q, want phc-2", updated.PasswordPHC)
	}
	// Timestamps are stored at millisecond precision, so compare against the
	// truncated creation time.
	if updated.UpdatedAt.Before(created.UpdatedAt.Truncate(time.Millisecond)) {
		t.Fatalf("updated_at went backwards: %v -> %v", created.UpdatedAt, updated.UpdatedAt)
	}
}

func TestUsersErrors(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.UserByUsername(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByUsername(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := st.UserByID(ctx, 42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByID(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpdatePassword(ctx, 42, "phc"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdatePassword(missing) error = %v, want ErrNotFound", err)
	}

	if _, err := st.CreateUser(ctx, store.User{Username: "admin", PasswordPHC: "phc"}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := st.CreateUser(ctx, store.User{Username: "admin", PasswordPHC: "phc"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate CreateUser error = %v, want ErrConflict", err)
	}
}
