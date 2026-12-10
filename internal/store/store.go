package store

// This file is the repository seam (blueprint 3.3/3.7). It declares the
// interface-segregated ports the admin surface and the inspector recorder
// consume, the plain record types they exchange, and the sentinel errors every
// implementation maps to. SQLite is the only v1 implementation
// (internal/store/sqlite); Postgres must be addable without touching callers,
// which is why nothing here mentions a driver, SQL, or a connection.
//
// The blueprint's shorthand (`Users { Create, ByUsername, ... }`) cannot be
// spelled literally in Go: Store embeds every port, and two embedded
// interfaces may not both declare `Create` with different signatures. The
// methods below are therefore prefixed per port (CreateUser, CreateSession,
// CreateConversation) - the shape is the blueprint's, the names are the
// compiler-required disambiguation.

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors. Implementations wrap them (errors.Is works) so callers can
// react without knowing the storage engine.
var (
	// ErrNotFound reports a missing row.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict reports a uniqueness violation (duplicate username, session
	// token hash, ...).
	ErrConflict = errors.New("store: conflict")
	// ErrNotConfigured is the NoopStore answer: this deployment has no
	// database (empty db_path), so the admin surface is disabled.
	ErrNotConfigured = errors.New("store: not configured")
)

// User is one admin account. PasswordPHC is the Argon2id PHC string produced
// by the admin auth layer (P3-03); the store never sees a plaintext password.
type User struct {
	ID          int64
	Username    string
	PasswordPHC string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Users stores admin accounts.
type Users interface {
	CreateUser(ctx context.Context, user User) (User, error)
	UserByUsername(ctx context.Context, username string) (User, error)
	UserByID(ctx context.Context, id int64) (User, error)
	UpdatePassword(ctx context.Context, id int64, passwordPHC string) error
}

// AdminSession is one logged-in admin session. TokenHash is the SHA-256 of the
// cookie token - the raw token is never stored. CSRFToken is the per-session
// double-submit token.
type AdminSession struct {
	ID        string
	UserID    int64
	TokenHash string
	CreatedAt time.Time
	ExpiresAt time.Time
	CSRFToken string
	UserAgent string
}

// AdminSessions stores admin login sessions.
type AdminSessions interface {
	CreateSession(ctx context.Context, session AdminSession) (AdminSession, error)
	GetSession(ctx context.Context, id string) (AdminSession, error)
	SessionByTokenHash(ctx context.Context, tokenHash string) (AdminSession, error)
	DeleteSession(ctx context.Context, id string) error
	// TouchSession atomically extends one session's expiry (the sliding
	// refresh). It replaces delete+create so a transient insert failure
	// cannot log the admin out.
	TouchSession(ctx context.Context, id string, expiresAt time.Time) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error)
}

// RequestRecord starts one request_log row (the RequestReceived mapping).
type RequestRecord struct {
	TraceID       string
	SessionID     string
	InvocationID  string
	ModelAlias    string
	ModelID       string
	Protocol      string
	ClientVersion string
	// Route labels the surface that produced the turn (bounded enum).
	Route        string
	PromptSHA256 string
	StartedAt    time.Time
	// RequestPayload is the captured request body per the inspector content
	// policy (empty when capture is off).
	RequestPayload string
}

// TurnRecord is one turns row (the LlmCall mapping).
type TurnRecord struct {
	RequestID           int64
	Iteration           int
	LlmDurationMs       int
	TTFTms              *int
	ToolNames           []string
	InputTokens         int
	OutputTokens        int
	CachedTokens        int
	CacheCreationTokens int
}

// RequestFinal finalizes a request_log row (the Outcome mapping).
type RequestFinal struct {
	Outcome         string
	ErrorCode       string
	ErrorDetail     string
	DurationMs      int
	TTFTms          *int
	ResponsePayload string
}

// RequestSummary is one row of the request list.
type RequestSummary struct {
	ID         int64
	TraceID    string
	SessionID  string
	ModelAlias string
	Outcome    string
	ErrorCode  string
	StartedAt  time.Time
	DurationMs int
}

// RequestDetail is one request with its turn timeline.
type RequestDetail struct {
	RequestSummary
	InvocationID    string
	ModelID         string
	Protocol        string
	ClientVersion   string
	Route           string
	PromptSHA256    string
	TTFTms          *int
	ErrorDetail     string
	RequestPayload  string
	ResponsePayload string
	Turns           []TurnRecord
}

// RequestFilter narrows ListRecent. Empty fields match everything; Limit <= 0
// selects the implementation default and Offset pages from the newest row.
type RequestFilter struct {
	SessionID  string
	ModelAlias string
	Outcome    string
	ErrorCode  string
	Limit      int
	Offset     int
}

// RequestLog stores request rows and their turns.
type RequestLog interface {
	InsertRequest(ctx context.Context, request RequestRecord) (int64, error)
	InsertTurn(ctx context.Context, turn TurnRecord) error
	FinalizeRequest(ctx context.Context, id int64, final RequestFinal) error
	ListRecent(ctx context.Context, filter RequestFilter) ([]RequestSummary, error)
	GetRequest(ctx context.Context, id int64) (RequestDetail, error)
}

// UsageEvent is one raw usage row (the Outcome mapping).
type UsageEvent struct {
	TS                  time.Time
	ModelAlias          string
	InputTokens         int
	OutputTokens        int
	CachedTokens        int
	CacheCreationTokens int
	ProviderCostMicros  int64
}

// UsageDaily is one aggregated day/model row: the retention rollup plus any
// still-raw events of that day.
type UsageDaily struct {
	Day                 string // YYYY-MM-DD, UTC
	ModelAlias          string
	InputTokens         int
	OutputTokens        int
	CachedTokens        int
	CacheCreationTokens int
	RequestCount        int
	ProviderCostMicros  int64
}

// UsageEvents stores raw usage events and reads the daily aggregate.
type UsageEvents interface {
	Insert(ctx context.Context, event UsageEvent) error
	DailyAggregate(ctx context.Context, since time.Time) ([]UsageDaily, error)
}

// PlaygroundConversation is one saved playground chat.
type PlaygroundConversation struct {
	ID        int64
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PlaygroundMessage is one message inside a playground conversation.
type PlaygroundMessage struct {
	ID             int64
	ConversationID int64
	Role           string
	Content        string
	CreatedAt      time.Time
}

// Playground stores the admin playground conversations.
type Playground interface {
	CreateConversation(ctx context.Context, title string) (PlaygroundConversation, error)
	AppendMessage(ctx context.Context, message PlaygroundMessage) (PlaygroundMessage, error)
	ListConversations(ctx context.Context) ([]PlaygroundConversation, error)
	GetConversation(ctx context.Context, id int64) (PlaygroundConversation, []PlaygroundMessage, error)
	DeleteConversation(ctx context.Context, id int64) error
}

// Store is the full persistence seam: the segregated ports plus lifecycle.
// Migrate is idempotent and forward-only; Close releases the backing
// resources.
type Store interface {
	Users
	AdminSessions
	RequestLog
	UsageEvents
	Playground
	Migrate() error
	Close() error
}

// Retainer prunes and rolls up the store's history. It is separate from Store
// because retention is an operational maintenance capability, not a surface
// the admin reads through.
type Retainer interface {
	Prune(ctx context.Context, policy RetentionPolicy) (RetentionResult, error)
}
