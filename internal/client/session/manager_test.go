package session

import (
	"context"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/client/conversation"
)

func openService(t *testing.T) *LocalService {
	t.Helper()
	store, err := OpenMemory(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewLocalService(store)
}

func message(content string) conversation.Event { return conversation.UserMessage{Content: content} }

func TestManagerCreateAndPersist(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(openService(t), strPtr("/tmp"), nil)
	events := []conversation.Event{message("hello"), conversation.Text{Content: "hi there"}}

	if err := manager.PersistEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	// Persisting the same events again is a no-op.
	if err := manager.PersistEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
}

func TestManagerCreateAndResume(t *testing.T) {
	ctx := context.Background()
	service := openService(t)

	sessionID := "01900000-0000-7000-8000-000000000001"
	if _, err := service.CreateSession(ctx, sessionID, strPtr("/project"), strPtr("/project")); err != nil {
		t.Fatal(err)
	}
	events := []conversation.Event{
		message("how do I list files?"),
		conversation.Text{Content: "Use ls"},
		conversation.ToolCall{ID: "tc_1", Name: "suggest_command", Input: []byte(`{"command":"ls -la"}`)},
	}
	parent := (*string)(nil)
	for _, event := range events {
		eventID := "event-" + eventTypeName(t, event)
		eventType, eventData, err := conversation.Serialize(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.AppendEvent(ctx, sessionID, eventID, parent, "inv-1", eventType, eventData); err != nil {
			t.Fatal(err)
		}
		id := eventID
		parent = &id
	}
	if err := service.UpdateServerSessionID(ctx, sessionID, "srv-abc"); err != nil {
		t.Fatal(err)
	}

	window := time.Hour
	stored, err := service.FindResumable(ctx, strPtr("/project"), strPtr("/project"), &window)
	if err != nil || stored == nil {
		t.Fatalf("stored = %+v, err = %v", stored, err)
	}

	manager, loaded, serverSessionID, lastEventTime, invocationID, err := Resume(ctx, service, stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 3 {
		t.Fatalf("loaded %d events", len(loaded))
	}
	if serverSessionID == nil || *serverSessionID != "srv-abc" {
		t.Fatalf("server session = %v", serverSessionID)
	}
	if invocationID == "inv-1" {
		t.Fatal("resume reused the old invocation ID")
	}
	if lastEventTime == nil {
		t.Fatal("no last event time")
	}
	if err := manager.PersistEvents(ctx, loaded); err != nil {
		t.Fatal(err)
	}
}

func eventTypeName(t *testing.T, event conversation.Event) string {
	t.Helper()
	eventType, _, err := conversation.Serialize(event)
	if err != nil {
		t.Fatal(err)
	}
	return eventType
}

// TestBranchMetadataStaysWithItsBranch: two managers continue one session;
// the resumed branch is the one written last, and only that branch's metadata
// comes with it.
func TestBranchMetadataStaysWithItsBranch(t *testing.T) {
	ctx := context.Background()
	service := openService(t)

	resume := func() *Manager {
		t.Helper()
		window := time.Hour
		stored, err := service.FindResumable(ctx, strPtr("/p"), nil, &window)
		if err != nil || stored == nil {
			t.Fatalf("stored = %+v, err = %v", stored, err)
		}
		manager, _, _, _, _, err := Resume(ctx, service, stored)
		if err != nil {
			t.Fatal(err)
		}
		return manager
	}

	a := NewManager(service, strPtr("/p"), nil)
	if err := a.PersistEvents(ctx, []conversation.Event{message("start")}); err != nil {
		t.Fatal(err)
	}
	b := resume()

	if err := b.PersistEvents(ctx, []conversation.Event{message("start"), message("from b")}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetBranchMetadata(ctx, "reads", "b's reads"); err != nil {
		t.Fatal(err)
	}
	if err := a.PersistEvents(ctx, []conversation.Event{message("start"), message("from a")}); err != nil {
		t.Fatal(err)
	}
	if value, ok, err := resume().GetBranchMetadata(ctx, "reads"); err != nil || ok {
		t.Fatalf("metadata = %q, %v, %v", value, ok, err)
	}

	if err := a.SetBranchMetadata(ctx, "reads", "a's reads"); err != nil {
		t.Fatal(err)
	}
	value, ok, err := resume().GetBranchMetadata(ctx, "reads")
	if err != nil || !ok || value != "a's reads" {
		t.Fatalf("metadata = %q, %v, %v", value, ok, err)
	}
}

func TestManagerIncrementalPersist(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(openService(t), strPtr("/tmp"), nil)
	events := []conversation.Event{message("first")}
	if err := manager.PersistEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	events = append(events, conversation.Text{Content: "response"}, message("second"))
	if err := manager.PersistEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
}

func TestManagerArchive(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(openService(t), strPtr("/tmp"), nil)
	if err := manager.Archive(ctx); err != nil {
		t.Fatal(err)
	}
	if err := manager.PersistEvents(ctx, []conversation.Event{message("a")}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Archive(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagerPersistServerSessionID(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(openService(t), strPtr("/tmp"), nil)
	if err := manager.PersistServerSessionID(ctx, "srv-123"); err != nil {
		t.Fatal(err)
	}
}
