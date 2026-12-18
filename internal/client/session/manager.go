package session

// Session manager and service seam, ported from upstream client/src/session.rs.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/protocol/uuid"
)

// Service is the storage seam the manager persists through.
type Service interface {
	CreateSession(ctx context.Context, id string, directory, vcsRoot *string) (StoredSession, error)
	FindResumable(ctx context.Context, directory, vcsRoot *string, window *time.Duration) (*StoredSession, error)
	LoadEvents(ctx context.Context, sessionID string) ([]StoredEvent, error)
	AppendEvent(ctx context.Context, sessionID, eventID string, parentID *string, invocationID, eventType, eventData string) error
	UpdateServerSessionID(ctx context.Context, sessionID, serverSessionID string) error
	Archive(ctx context.Context, sessionID string) error
	GetMetadata(ctx context.Context, sessionID, key string) (string, bool, error)
	SetMetadata(ctx context.Context, sessionID, key, value string) error
}

// LocalService is the SQLite-backed Service.
type LocalService struct {
	store *Store
}

// NewLocalService wraps a store.
func NewLocalService(store *Store) *LocalService {
	return &LocalService{store: store}
}

func (s *LocalService) CreateSession(ctx context.Context, id string, directory, vcsRoot *string) (StoredSession, error) {
	return s.store.CreateSession(ctx, id, directory, vcsRoot)
}

func (s *LocalService) FindResumable(ctx context.Context, directory, vcsRoot *string, window *time.Duration) (*StoredSession, error) {
	return s.store.FindResumableSession(ctx, directory, vcsRoot, window)
}

func (s *LocalService) LoadEvents(ctx context.Context, sessionID string) ([]StoredEvent, error) {
	return s.store.LoadEvents(ctx, sessionID)
}

func (s *LocalService) AppendEvent(ctx context.Context, sessionID, eventID string, parentID *string, invocationID, eventType, eventData string) error {
	return s.store.AppendEvent(ctx, sessionID, eventID, parentID, invocationID, eventType, eventData)
}

func (s *LocalService) UpdateServerSessionID(ctx context.Context, sessionID, serverSessionID string) error {
	return s.store.UpdateServerSessionID(ctx, sessionID, serverSessionID)
}

func (s *LocalService) Archive(ctx context.Context, sessionID string) error {
	return s.store.ArchiveSession(ctx, sessionID)
}

func (s *LocalService) GetMetadata(ctx context.Context, sessionID, key string) (string, bool, error) {
	return s.store.GetMetadata(ctx, sessionID, key)
}

func (s *LocalService) SetMetadata(ctx context.Context, sessionID, key, value string) error {
	return s.store.SetMetadata(ctx, sessionID, key, value)
}

// Manager owns the current session identity, tracks what has been persisted,
// and serializes conversation events to the storage format.
type Manager struct {
	service      Service
	sessionID    string
	invocationID string
	// persistedCount is the number of events already persisted; PersistEvents
	// writes only the delta.
	persistedCount int
	// headID is the last persisted event, used as the next parent.
	headID *string
	// directory and vcsRoot create the session row on /new.
	directory *string
	vcsRoot   *string
	// persistedToDB reports whether the session row exists. New sessions are
	// deferred until the first event, so empty sessions do not linger and get
	// spuriously resumed.
	persistedToDB bool
}

// NewManager creates a manager for a fresh session. The database row is
// deferred until the first event is persisted.
func NewManager(service Service, directory, vcsRoot *string) *Manager {
	return &Manager{
		service:      service,
		sessionID:    uuid.Generate(),
		invocationID: uuid.Generate(),
		directory:    directory,
		vcsRoot:      vcsRoot,
	}
}

// Resume loads an existing session and returns a manager for it, its
// deserialized events, the server session ID, the last stored event time, and
// the new invocation ID.
func Resume(ctx context.Context, service Service, stored *StoredSession) (*Manager, []conversation.Event, *string, *int64, string, error) {
	invocationID := uuid.Generate()
	storedEvents, err := service.LoadEvents(ctx, stored.ID)
	if err != nil {
		return nil, nil, nil, nil, "", err
	}

	events := make([]conversation.Event, 0, len(storedEvents))
	var lastEventID *string
	var lastEventTime *int64
	for _, stored := range storedEvents {
		event, err := conversation.Deserialize(stored.EventType, stored.EventData)
		if err != nil {
			return nil, nil, nil, nil, "", err
		}
		events = append(events, event)
		id := stored.ID
		lastEventID = &id
		created := stored.CreatedAt
		lastEventTime = &created
	}

	manager := &Manager{
		service:        service,
		sessionID:      stored.ID,
		invocationID:   invocationID,
		persistedCount: len(events),
		headID:         lastEventID,
		directory:      stored.Directory,
		vcsRoot:        stored.VCSRoot,
		persistedToDB:  true,
	}
	return manager, events, stored.ServerSessionID, lastEventTime, invocationID, nil
}

// ensurePersisted creates the session row.
func (m *Manager) ensurePersisted(ctx context.Context) error {
	if m.persistedToDB {
		return nil
	}
	if _, err := m.service.CreateSession(ctx, m.sessionID, m.directory, m.vcsRoot); err != nil {
		return err
	}
	m.persistedToDB = true
	return nil
}

// PersistEvents writes events added since the last call.
func (m *Manager) PersistEvents(ctx context.Context, events []conversation.Event) error {
	if m.persistedCount >= len(events) {
		return nil
	}
	if err := m.ensurePersisted(ctx); err != nil {
		return err
	}
	for _, event := range events[m.persistedCount:] {
		eventID := uuid.Generate()
		eventType, eventData, err := conversation.Serialize(event)
		if err != nil {
			return err
		}
		if err := m.service.AppendEvent(ctx, m.sessionID, eventID, m.headID, m.invocationID, eventType, eventData); err != nil {
			return err
		}
		id := eventID
		m.headID = &id
		m.persistedCount++
	}
	return nil
}

// PersistServerSessionID records the server session ID.
func (m *Manager) PersistServerSessionID(ctx context.Context, serverSessionID string) error {
	if err := m.ensurePersisted(ctx); err != nil {
		return err
	}
	return m.service.UpdateServerSessionID(ctx, m.sessionID, serverSessionID)
}

// Archive archives the current session if it was persisted.
func (m *Manager) Archive(ctx context.Context) error {
	if !m.persistedToDB {
		return nil
	}
	return m.service.Archive(ctx, m.sessionID)
}

// ArchiveAndReset archives the current session and continues as sessionID,
// which the app chose so its per-session state moves along with it.
func (m *Manager) ArchiveAndReset(ctx context.Context, sessionID string) error {
	if m.persistedToDB {
		if err := m.service.Archive(ctx, m.sessionID); err != nil {
			return err
		}
	}
	m.sessionID = sessionID
	m.invocationID = uuid.Generate()
	m.persistedCount = 0
	m.headID = nil
	m.persistedToDB = false
	return nil
}

// SessionID is the local session identity.
func (m *Manager) SessionID() string { return m.sessionID }

// InvocationID is this invocation's identity.
func (m *Manager) InvocationID() string { return m.invocationID }

// GetMetadata reads a metadata value for the current session.
func (m *Manager) GetMetadata(ctx context.Context, key string) (string, bool, error) {
	if !m.persistedToDB {
		return "", false, nil
	}
	return m.service.GetMetadata(ctx, m.sessionID, key)
}

// SetMetadata writes a metadata value for the current session.
func (m *Manager) SetMetadata(ctx context.Context, key, value string) error {
	if err := m.ensurePersisted(ctx); err != nil {
		return err
	}
	return m.service.SetMetadata(ctx, m.sessionID, key, value)
}

// branchMetadata is a metadata value and the head of the branch it was saved
// on. Persisted: do not rename fields.
type branchMetadata struct {
	HeadID *string `json:"head_id"`
	Value  string  `json:"value"`
}

// SetBranchMetadata writes a metadata value visible only to a resume of the
// same branch.
func (m *Manager) SetBranchMetadata(ctx context.Context, key, value string) error {
	tagged, err := json.Marshal(branchMetadata{HeadID: m.headID, Value: value})
	if err != nil {
		return fmt.Errorf("session: branch metadata: %w", err)
	}
	return m.SetMetadata(ctx, key, string(tagged))
}

// GetBranchMetadata reads what SetBranchMetadata saved on this branch. It is
// absent when another terminal continuing the session saved its own since, and
// for an untagged value from an older client.
func (m *Manager) GetBranchMetadata(ctx context.Context, key string) (string, bool, error) {
	raw, ok, err := m.GetMetadata(ctx, key)
	if err != nil || !ok {
		return "", false, err
	}
	var tagged branchMetadata
	if err := json.Unmarshal([]byte(raw), &tagged); err != nil {
		return "", false, nil
	}
	sameBranch := (tagged.HeadID == nil && m.headID == nil) ||
		(tagged.HeadID != nil && m.headID != nil && *tagged.HeadID == *m.headID)
	if !sameBranch {
		return "", false, nil
	}
	return tagged.Value, true, nil
}
