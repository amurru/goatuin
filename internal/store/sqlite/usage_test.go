package sqlite

// Usage event CRUD plus the retention rollup (P3-02 acceptance): the daily
// aggregate matches the raw sums of the pruned window and stays idempotent.

import (
	"context"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// usageKey identifies one aggregate row.
type usageKey struct {
	day   string
	model string
}

// expectedAggregate sums events into the same (day, model) shape the query
// returns.
func expectedAggregate(events []store.UsageEvent) map[usageKey]store.UsageDaily {
	expected := make(map[usageKey]store.UsageDaily)
	for _, event := range events {
		key := usageKey{day: event.TS.UTC().Format("2006-01-02"), model: event.ModelAlias}
		row := expected[key]
		row.Day = key.day
		row.ModelAlias = key.model
		row.InputTokens += event.InputTokens
		row.OutputTokens += event.OutputTokens
		row.CachedTokens += event.CachedTokens
		row.CacheCreationTokens += event.CacheCreationTokens
		row.RequestCount++
		row.ProviderCostMicros += event.ProviderCostMicros
		expected[key] = row
	}
	return expected
}

// assertAggregate compares the query result with the expected sums.
func assertAggregate(t *testing.T, st *Store, since time.Time, expected map[usageKey]store.UsageDaily) {
	t.Helper()
	got, err := st.DailyAggregate(context.Background(), since)
	if err != nil {
		t.Fatalf("DailyAggregate: %v", err)
	}
	if len(got) != len(expected) {
		t.Fatalf("DailyAggregate rows = %d, want %d (%+v)", len(got), len(expected), got)
	}
	for _, row := range got {
		want, ok := expected[usageKey{day: row.Day, model: row.ModelAlias}]
		if !ok {
			t.Fatalf("unexpected aggregate row %+v", row)
		}
		if row != want {
			t.Fatalf("aggregate row %+v, want %+v", row, want)
		}
	}
}

func TestUsageEventsRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	day := time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)

	events := []store.UsageEvent{
		{TS: day, ModelAlias: "fast", InputTokens: 10, OutputTokens: 1, ProviderCostMicros: 100},
		{TS: day.Add(time.Hour), ModelAlias: "fast", InputTokens: 20, OutputTokens: 2, ProviderCostMicros: 200},
		{TS: day.Add(2 * time.Hour), ModelAlias: "deep", InputTokens: 5, OutputTokens: 3},
	}
	for _, event := range events {
		if err := st.Insert(ctx, event); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	assertAggregate(t, st, time.Time{}, expectedAggregate(events))
	// A since after the events filters them out.
	assertAggregate(t, st, day.Add(48*time.Hour), map[usageKey]store.UsageDaily{})
}

func TestPruneUsageRollsUpAndKeepsAggregates(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	old := []store.UsageEvent{
		{TS: now.Add(-100 * 24 * time.Hour), ModelAlias: "fast", InputTokens: 100, OutputTokens: 10, CachedTokens: 1, ProviderCostMicros: 1000},
		{TS: now.Add(-100 * 24 * time.Hour).Add(time.Minute), ModelAlias: "fast", InputTokens: 50, OutputTokens: 5, CacheCreationTokens: 2},
		{TS: now.Add(-95 * 24 * time.Hour), ModelAlias: "deep", InputTokens: 7, OutputTokens: 70, ProviderCostMicros: 7},
	}
	recent := []store.UsageEvent{
		{TS: now.Add(-time.Hour), ModelAlias: "fast", InputTokens: 9, OutputTokens: 9, ProviderCostMicros: 9},
		{TS: now.Add(-time.Minute), ModelAlias: "deep", InputTokens: 1, OutputTokens: 1},
	}
	for _, event := range append(append([]store.UsageEvent{}, old...), recent...) {
		if err := st.Insert(ctx, event); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	policy := store.RetentionPolicy{UsageRawMaxAge: store.DefaultUsageRawMaxAge}
	result, err := st.Prune(ctx, policy)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.UsageEventsRolledUp != int64(len(old)) || result.UsageEventsDeleted != int64(len(old)) {
		t.Fatalf("Prune usage counts = rolled %d deleted %d, want %d/%d",
			result.UsageEventsRolledUp, result.UsageEventsDeleted, len(old), len(old))
	}
	if rows := countRows(t, st, `SELECT COUNT(*) FROM usage_events`); rows != len(recent) {
		t.Fatalf("raw usage rows = %d, want %d", rows, len(recent))
	}

	// The rollup table holds exactly the sums of the pruned window.
	var rolledUp int
	if err := st.read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usage_daily`).Scan(&rolledUp); err != nil {
		t.Fatalf("count usage_daily: %v", err)
	}
	if rolledUp != len(expectedAggregate(old)) {
		t.Fatalf("usage_daily rows = %d, want %d", rolledUp, len(expectedAggregate(old)))
	}

	// The aggregate over everything still matches all raw events ever inserted.
	assertAggregate(t, st, time.Time{}, expectedAggregate(append(append([]store.UsageEvent{}, old...), recent...)))

	// A second sweep has nothing old left: counts stay and the aggregate is
	// unchanged (no double counting).
	again, err := st.Prune(ctx, policy)
	if err != nil {
		t.Fatalf("second Prune: %v", err)
	}
	if again.UsageEventsRolledUp != 0 || again.UsageEventsDeleted != 0 {
		t.Fatalf("second Prune = %+v, want zero counts", again)
	}
	assertAggregate(t, st, time.Time{}, expectedAggregate(append(append([]store.UsageEvent{}, old...), recent...)))
}
