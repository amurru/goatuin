package sqlite

// Playground conversation rows (store.Playground).

import (
	"context"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// CreateConversation inserts one conversation and returns it with its ID.
func (s *Store) CreateConversation(ctx context.Context, title string) (store.PlaygroundConversation, error) {
	defer s.observeWrite(time.Now())
	now := s.now()
	result, err := s.write.ExecContext(ctx,
		`INSERT INTO playground_conversations (title, created_at, updated_at) VALUES (?, ?, ?)`,
		title, millis(now), millis(now),
	)
	if err != nil {
		return store.PlaygroundConversation{}, wrap("create conversation", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return store.PlaygroundConversation{}, wrap("create conversation id", err)
	}
	return store.PlaygroundConversation{ID: id, Title: title, CreatedAt: now, UpdatedAt: now}, nil
}

// AppendMessage inserts one message and bumps its conversation's updated_at.
func (s *Store) AppendMessage(ctx context.Context, message store.PlaygroundMessage) (store.PlaygroundMessage, error) {
	defer s.observeWrite(time.Now())
	if message.CreatedAt.IsZero() {
		message.CreatedAt = s.now()
	}

	transaction, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return store.PlaygroundMessage{}, wrap("append message", err)
	}
	defer func() { _ = transaction.Rollback() }()

	result, err := transaction.ExecContext(ctx,
		`INSERT INTO playground_messages (conversation_id, role, content, created_at) VALUES (?, ?, ?, ?)`,
		message.ConversationID, message.Role, message.Content, millis(message.CreatedAt),
	)
	if err != nil {
		return store.PlaygroundMessage{}, wrap("append message", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return store.PlaygroundMessage{}, wrap("append message id", err)
	}
	if _, err := transaction.ExecContext(ctx,
		`UPDATE playground_conversations SET updated_at = ? WHERE id = ?`,
		millis(message.CreatedAt), message.ConversationID,
	); err != nil {
		return store.PlaygroundMessage{}, wrap("touch conversation", err)
	}
	if err := transaction.Commit(); err != nil {
		return store.PlaygroundMessage{}, wrap("append message", err)
	}
	message.ID = id
	return message, nil
}

// ListConversations returns every conversation, most recently updated first.
func (s *Store) ListConversations(ctx context.Context) ([]store.PlaygroundConversation, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, title, created_at, updated_at FROM playground_conversations ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, wrap("list conversations", err)
	}
	defer rows.Close()

	var conversations []store.PlaygroundConversation
	for rows.Next() {
		var (
			conversation         store.PlaygroundConversation
			createdAt, updatedAt int64
		)
		if err := rows.Scan(&conversation.ID, &conversation.Title, &createdAt, &updatedAt); err != nil {
			return nil, wrap("list conversations", err)
		}
		conversation.CreatedAt = fromMillis(createdAt)
		conversation.UpdatedAt = fromMillis(updatedAt)
		conversations = append(conversations, conversation)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list conversations", err)
	}
	return conversations, nil
}

// GetConversation returns one conversation with its messages in order.
func (s *Store) GetConversation(ctx context.Context, id int64) (store.PlaygroundConversation, []store.PlaygroundMessage, error) {
	var (
		conversation         store.PlaygroundConversation
		createdAt, updatedAt int64
	)
	err := s.read.QueryRowContext(ctx,
		`SELECT id, title, created_at, updated_at FROM playground_conversations WHERE id = ?`, id,
	).Scan(&conversation.ID, &conversation.Title, &createdAt, &updatedAt)
	if err != nil {
		return store.PlaygroundConversation{}, nil, wrap("get conversation", err)
	}
	conversation.CreatedAt = fromMillis(createdAt)
	conversation.UpdatedAt = fromMillis(updatedAt)

	rows, err := s.read.QueryContext(ctx,
		`SELECT id, conversation_id, role, content, created_at
		   FROM playground_messages WHERE conversation_id = ? ORDER BY id`, id)
	if err != nil {
		return store.PlaygroundConversation{}, nil, wrap("get conversation messages", err)
	}
	defer rows.Close()

	var messages []store.PlaygroundMessage
	for rows.Next() {
		var (
			message   store.PlaygroundMessage
			createdAt int64
		)
		if err := rows.Scan(&message.ID, &message.ConversationID, &message.Role, &message.Content, &createdAt); err != nil {
			return store.PlaygroundConversation{}, nil, wrap("get conversation messages", err)
		}
		message.CreatedAt = fromMillis(createdAt)
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return store.PlaygroundConversation{}, nil, wrap("get conversation messages", err)
	}
	return conversation, messages, nil
}

// DeleteConversation removes one conversation; its messages cascade.
func (s *Store) DeleteConversation(ctx context.Context, id int64) error {
	defer s.observeWrite(time.Now())
	if _, err := s.write.ExecContext(ctx, `DELETE FROM playground_conversations WHERE id = ?`, id); err != nil {
		return wrap("delete conversation", err)
	}
	return nil
}
