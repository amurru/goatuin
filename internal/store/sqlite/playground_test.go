package sqlite

// Playground CRUD round-trip (P3-01 acceptance).

import (
	"context"
	"errors"
	"testing"

	"github.com/amurru/goatuin/internal/store"
)

func TestPlaygroundCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	conversation, err := st.CreateConversation(ctx, "first chat")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if conversation.ID == 0 || conversation.Title != "first chat" {
		t.Fatalf("CreateConversation = %+v", conversation)
	}

	userMessage, err := st.AppendMessage(ctx, store.PlaygroundMessage{
		ConversationID: conversation.ID, Role: "user", Content: "hello",
	})
	if err != nil {
		t.Fatalf("AppendMessage user: %v", err)
	}
	assistantMessage, err := st.AppendMessage(ctx, store.PlaygroundMessage{
		ConversationID: conversation.ID, Role: "assistant", Content: "hi",
	})
	if err != nil {
		t.Fatalf("AppendMessage assistant: %v", err)
	}
	if userMessage.ID == 0 || assistantMessage.ID == 0 {
		t.Fatalf("AppendMessage IDs = %d/%d, want set", userMessage.ID, assistantMessage.ID)
	}

	conversations, err := st.ListConversations(ctx)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(conversations) != 1 || conversations[0].ID != conversation.ID {
		t.Fatalf("ListConversations = %+v", conversations)
	}

	loaded, messages, err := st.GetConversation(ctx, conversation.ID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if loaded.ID != conversation.ID {
		t.Fatalf("GetConversation ID = %d, want %d", loaded.ID, conversation.ID)
	}
	if len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "assistant" {
		t.Fatalf("GetConversation messages = %+v", messages)
	}

	if err := st.DeleteConversation(ctx, conversation.ID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	if _, _, err := st.GetConversation(ctx, conversation.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetConversation after delete error = %v, want ErrNotFound", err)
	}
	// Messages cascade with the conversation.
	if rows := countRows(t, st, `SELECT COUNT(*) FROM playground_messages`); rows != 0 {
		t.Fatalf("playground messages after delete = %d, want 0", rows)
	}
}
