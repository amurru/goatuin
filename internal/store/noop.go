package store

// NoopStore is the store for a deployment with no database (empty db_path):
// goatuin stays a pure drop-in CLI without one, and the admin surface answers
// "store not configured" instead of crashing. Every data method reports
// ErrNotConfigured; lifecycle calls succeed because there is nothing to do.

import (
	"context"
	"time"
)

// NoopStore implements Store with no backing storage.
type NoopStore struct{}

// NewNoop returns the disabled store.
func NewNoop() NoopStore { return NoopStore{} }

var _ Store = NoopStore{}

// Migrate implements Store.
func (NoopStore) Migrate() error { return nil }

// Close implements Store.
func (NoopStore) Close() error { return nil }

// CreateUser implements Users.
func (NoopStore) CreateUser(context.Context, User) (User, error) {
	return User{}, ErrNotConfigured
}

// UserByUsername implements Users.
func (NoopStore) UserByUsername(context.Context, string) (User, error) {
	return User{}, ErrNotConfigured
}

// UserByID implements Users.
func (NoopStore) UserByID(context.Context, int64) (User, error) {
	return User{}, ErrNotConfigured
}

// UpdatePassword implements Users.
func (NoopStore) UpdatePassword(context.Context, int64, string) error {
	return ErrNotConfigured
}

// CreateSession implements AdminSessions.
func (NoopStore) CreateSession(context.Context, AdminSession) (AdminSession, error) {
	return AdminSession{}, ErrNotConfigured
}

// GetSession implements AdminSessions.
func (NoopStore) GetSession(context.Context, string) (AdminSession, error) {
	return AdminSession{}, ErrNotConfigured
}

// SessionByTokenHash implements AdminSessions.
func (NoopStore) SessionByTokenHash(context.Context, string) (AdminSession, error) {
	return AdminSession{}, ErrNotConfigured
}

// DeleteSession implements AdminSessions.
func (NoopStore) DeleteSession(context.Context, string) error {
	return ErrNotConfigured
}

// TouchSession implements AdminSessions.
func (NoopStore) TouchSession(context.Context, string, time.Time) error {
	return ErrNotConfigured
}

// DeleteExpiredSessions implements AdminSessions.
func (NoopStore) DeleteExpiredSessions(context.Context, time.Time) (int64, error) {
	return 0, ErrNotConfigured
}

// InsertRequest implements RequestLog.
func (NoopStore) InsertRequest(context.Context, RequestRecord) (int64, error) {
	return 0, ErrNotConfigured
}

// InsertTurn implements RequestLog.
func (NoopStore) InsertTurn(context.Context, TurnRecord) error {
	return ErrNotConfigured
}

// FinalizeRequest implements RequestLog.
func (NoopStore) FinalizeRequest(context.Context, int64, RequestFinal) error {
	return ErrNotConfigured
}

// ListRecent implements RequestLog.
func (NoopStore) ListRecent(context.Context, RequestFilter) ([]RequestSummary, error) {
	return nil, ErrNotConfigured
}

// GetRequest implements RequestLog.
func (NoopStore) GetRequest(context.Context, int64) (RequestDetail, error) {
	return RequestDetail{}, ErrNotConfigured
}

// Insert implements UsageEvents.
func (NoopStore) Insert(context.Context, UsageEvent) error {
	return ErrNotConfigured
}

// DailyAggregate implements UsageEvents.
func (NoopStore) DailyAggregate(context.Context, time.Time) ([]UsageDaily, error) {
	return nil, ErrNotConfigured
}

// CreateConversation implements Playground.
func (NoopStore) CreateConversation(context.Context, string) (PlaygroundConversation, error) {
	return PlaygroundConversation{}, ErrNotConfigured
}

// AppendMessage implements Playground.
func (NoopStore) AppendMessage(context.Context, PlaygroundMessage) (PlaygroundMessage, error) {
	return PlaygroundMessage{}, ErrNotConfigured
}

// ListConversations implements Playground.
func (NoopStore) ListConversations(context.Context) ([]PlaygroundConversation, error) {
	return nil, ErrNotConfigured
}

// GetConversation implements Playground.
func (NoopStore) GetConversation(context.Context, int64) (PlaygroundConversation, []PlaygroundMessage, error) {
	return PlaygroundConversation{}, nil, ErrNotConfigured
}

// DeleteConversation implements Playground.
func (NoopStore) DeleteConversation(context.Context, int64) error {
	return ErrNotConfigured
}

// Prune implements Retainer: with no database there is nothing to prune.
func (NoopStore) Prune(context.Context, RetentionPolicy) (RetentionResult, error) {
	return RetentionResult{}, nil
}
