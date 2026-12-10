package store

// NoopStore tests (P3-01 acceptance): the disabled store satisfies Store,
// reports ErrNotConfigured from every data method, and its lifecycle calls
// succeed so the server boots without a database.

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNoopStoreImplementsStore(t *testing.T) {
	var st Store = NewNoop()
	if err := st.Migrate(); err != nil {
		t.Fatalf("NoopStore.Migrate = %v, want nil", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("NoopStore.Close = %v, want nil", err)
	}

	var retainer Retainer = NewNoop()
	result, err := retainer.Prune(context.Background(), DefaultRetentionPolicy())
	if err != nil || result != (RetentionResult{}) {
		t.Fatalf("NoopStore.Prune = %+v, %v; want zero, nil", result, err)
	}
}

func TestNoopStoreReportsNotConfigured(t *testing.T) {
	ctx := context.Background()
	st := NewNoop()

	calls := []struct {
		name string
		call func() error
	}{
		{"CreateUser", func() error { _, err := st.CreateUser(ctx, User{}); return err }},
		{"UserByUsername", func() error { _, err := st.UserByUsername(ctx, "admin"); return err }},
		{"UserByID", func() error { _, err := st.UserByID(ctx, 1); return err }},
		{"UpdatePassword", func() error { return st.UpdatePassword(ctx, 1, "phc") }},
		{"CreateSession", func() error { _, err := st.CreateSession(ctx, AdminSession{}); return err }},
		{"GetSession", func() error { _, err := st.GetSession(ctx, "id"); return err }},
		{"SessionByTokenHash", func() error { _, err := st.SessionByTokenHash(ctx, "hash"); return err }},
		{"DeleteSession", func() error { return st.DeleteSession(ctx, "id") }},
		{"TouchSession", func() error { return st.TouchSession(ctx, "id", time.Now()) }},
		{"DeleteExpiredSessions", func() error { _, err := st.DeleteExpiredSessions(ctx, time.Now()); return err }},
		{"InsertRequest", func() error { _, err := st.InsertRequest(ctx, RequestRecord{}); return err }},
		{"InsertTurn", func() error { return st.InsertTurn(ctx, TurnRecord{}) }},
		{"FinalizeRequest", func() error { return st.FinalizeRequest(ctx, 1, RequestFinal{}) }},
		{"ListRecent", func() error { _, err := st.ListRecent(ctx, RequestFilter{}); return err }},
		{"GetRequest", func() error { _, err := st.GetRequest(ctx, 1); return err }},
		{"Insert", func() error { return st.Insert(ctx, UsageEvent{}) }},
		{"DailyAggregate", func() error { _, err := st.DailyAggregate(ctx, time.Time{}); return err }},
		{"CreateConversation", func() error { _, err := st.CreateConversation(ctx, "title"); return err }},
		{"AppendMessage", func() error { _, err := st.AppendMessage(ctx, PlaygroundMessage{}); return err }},
		{"ListConversations", func() error { _, err := st.ListConversations(ctx); return err }},
		{"GetConversation", func() error { _, _, err := st.GetConversation(ctx, 1); return err }},
		{"DeleteConversation", func() error { return st.DeleteConversation(ctx, 1) }},
	}

	for _, call := range calls {
		if err := call.call(); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("NoopStore.%s error = %v, want ErrNotConfigured", call.name, err)
		}
	}
}
