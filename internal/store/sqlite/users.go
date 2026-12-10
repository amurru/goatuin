package sqlite

// Admin user rows (store.Users).

import (
	"context"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// CreateUser inserts one admin account and returns it with its assigned ID.
func (s *Store) CreateUser(ctx context.Context, user store.User) (store.User, error) {
	defer s.observeWrite(time.Now())
	if user.CreatedAt.IsZero() {
		user.CreatedAt = s.now()
	}
	if user.UpdatedAt.IsZero() {
		user.UpdatedAt = user.CreatedAt
	}

	result, err := s.write.ExecContext(ctx,
		`INSERT INTO users (username, password_phc, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		user.Username, user.PasswordPHC, millis(user.CreatedAt), millis(user.UpdatedAt),
	)
	if err != nil {
		return store.User{}, wrap("create user", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return store.User{}, wrap("create user id", err)
	}
	user.ID = id
	return user, nil
}

// UserByUsername loads one account by its unique username.
func (s *Store) UserByUsername(ctx context.Context, username string) (store.User, error) {
	return s.scanUser(ctx,
		`SELECT id, username, password_phc, created_at, updated_at FROM users WHERE username = ?`,
		username)
}

// UserByID loads one account by ID.
func (s *Store) UserByID(ctx context.Context, id int64) (store.User, error) {
	return s.scanUser(ctx,
		`SELECT id, username, password_phc, created_at, updated_at FROM users WHERE id = ?`,
		id)
}

// scanUser runs a single-row user query.
func (s *Store) scanUser(ctx context.Context, query string, argument any) (store.User, error) {
	var (
		user                 store.User
		createdAt, updatedAt int64
	)
	err := s.read.QueryRowContext(ctx, query, argument).Scan(
		&user.ID, &user.Username, &user.PasswordPHC, &createdAt, &updatedAt,
	)
	if err != nil {
		return store.User{}, wrap("user", err)
	}
	user.CreatedAt = fromMillis(createdAt)
	user.UpdatedAt = fromMillis(updatedAt)
	return user, nil
}

// UpdatePassword replaces one account's password hash.
func (s *Store) UpdatePassword(ctx context.Context, id int64, passwordPHC string) error {
	defer s.observeWrite(time.Now())
	result, err := s.write.ExecContext(ctx,
		`UPDATE users SET password_phc = ?, updated_at = ? WHERE id = ?`,
		passwordPHC, millis(s.now()), id,
	)
	if err != nil {
		return wrap("update password", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return wrap("update password", err)
	}
	if affected == 0 {
		return wrap("update password", store.ErrNotFound)
	}
	return nil
}
