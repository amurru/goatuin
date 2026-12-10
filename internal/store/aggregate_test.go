package store

// Aggregate helper tests (P3-05): the request tally pages the RequestLog port
// newest-first, counts non-success terminal outcomes as failures, and stops at
// the first row older than the window.

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeRequestLog serves a fixed summary list through ListRecent; every other
// port method is unused.
type fakeRequestLog struct {
	RequestLog
	rows  []RequestSummary
	calls int
	err   error
}

func (fake *fakeRequestLog) ListRecent(_ context.Context, filter RequestFilter) ([]RequestSummary, error) {
	fake.calls++
	if fake.err != nil {
		return nil, fake.err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = len(fake.rows)
	}
	start := filter.Offset
	if start >= len(fake.rows) {
		return nil, nil
	}
	end := start + limit
	if end > len(fake.rows) {
		end = len(fake.rows)
	}
	return fake.rows[start:end], nil
}

// requestRow builds one summary at a timestamp with an outcome.
func requestRow(startedAt time.Time, outcome string) RequestSummary {
	return RequestSummary{StartedAt: startedAt, Outcome: outcome}
}

func TestCountRequestsSinceTalliesToday(t *testing.T) {
	now := time.Date(2026, time.December, 8, 15, 0, 0, 0, time.UTC)
	since := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)
	fake := &fakeRequestLog{rows: []RequestSummary{
		requestRow(now, "success"),
		requestRow(now.Add(-time.Hour), "failed"),
		requestRow(now.Add(-2*time.Hour), ""), // in flight: a request, not a failure
		requestRow(now.Add(-3*time.Hour), "cancelled"),
		requestRow(since.Add(-time.Minute), "failed"), // yesterday
		requestRow(since.Add(-25*time.Hour), "success"),
	}}

	counts, err := CountRequestsSince(context.Background(), fake, since)
	if err != nil {
		t.Fatalf("CountRequestsSince: %v", err)
	}
	if counts.Total != 4 || counts.Failed != 2 {
		t.Fatalf("counts = %+v, want total 4 failed 2", counts)
	}
}

func TestCountRequestsSincePagesThroughLongHistory(t *testing.T) {
	now := time.Date(2026, time.December, 8, 15, 0, 0, 0, time.UTC)
	since := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)

	fake := &fakeRequestLog{}
	for index := 0; index < 1200; index++ {
		outcome := "success"
		if index%3 == 0 {
			outcome = "failed"
		}
		fake.rows = append(fake.rows, requestRow(now.Add(-time.Duration(index)*time.Second), outcome))
	}

	counts, err := CountRequestsSince(context.Background(), fake, since)
	if err != nil {
		t.Fatalf("CountRequestsSince: %v", err)
	}
	if counts.Total != 1200 || counts.Failed != 400 {
		t.Fatalf("counts = %+v, want total 1200 failed 400", counts)
	}
	if fake.calls != 3 { // 500 + 500 + 200
		t.Fatalf("ListRecent calls = %d, want 3", fake.calls)
	}
}

func TestCountRequestsSinceStopsAtWindowEdge(t *testing.T) {
	now := time.Date(2026, time.December, 8, 15, 0, 0, 0, time.UTC)
	since := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)

	fake := &fakeRequestLog{}
	for index := 0; index < 550; index++ {
		fake.rows = append(fake.rows, requestRow(now.Add(-time.Duration(index)*time.Second), "success"))
	}
	for index := 0; index < 500; index++ {
		fake.rows = append(fake.rows, requestRow(since.Add(-time.Hour), "failed"))
	}

	counts, err := CountRequestsSince(context.Background(), fake, since)
	if err != nil {
		t.Fatalf("CountRequestsSince: %v", err)
	}
	if counts.Total != 550 || counts.Failed != 0 {
		t.Fatalf("counts = %+v, want total 550 failed 0", counts)
	}
	if fake.calls != 2 {
		t.Fatalf("ListRecent calls = %d, want 2 (scan stops at the window edge)", fake.calls)
	}
}

func TestCountRequestsSincePropagatesStoreError(t *testing.T) {
	fake := &fakeRequestLog{err: errors.New("disk on fire")}
	if _, err := CountRequestsSince(context.Background(), fake, time.Time{}); err == nil {
		t.Fatal("CountRequestsSince swallowed the store error")
	}
}

func TestSummarizeUsageGroupsModelsAndDays(t *testing.T) {
	rows := []UsageDaily{
		{Day: "2026-12-01", ModelAlias: "fast", InputTokens: 10, OutputTokens: 5, CachedTokens: 1, CacheCreationTokens: 2, ProviderCostMicros: 100},
		{Day: "2026-12-01", ModelAlias: "deep", InputTokens: 20, OutputTokens: 7},
		{Day: "2026-12-02", ModelAlias: "fast", InputTokens: 1, OutputTokens: 1, ProviderCostMicros: 50},
	}

	summary := SummarizeUsage(rows)

	if len(summary.Models) != 2 {
		t.Fatalf("models = %d, want 2 (%+v)", len(summary.Models), summary.Models)
	}
	deep, fast := summary.Models[0], summary.Models[1] // sorted by alias
	if deep.ModelAlias != "deep" || deep.TotalTokens != 27 || deep.Days != 1 {
		t.Errorf("deep = %+v, want 27 tokens over 1 day", deep)
	}
	if fast.ModelAlias != "fast" || fast.TotalTokens != 20 || fast.Days != 2 {
		t.Errorf("fast = %+v, want 20 tokens over 2 days", fast)
	}
	if got := fast.AverageTokensPerDay(); got != 10 {
		t.Errorf("fast average = %v, want 10", got)
	}
	if fast.ProviderCostMicros != 150 || summary.TotalCostMicros != 150 || !summary.HasCost {
		t.Errorf("cost = %d total %d has %t, want 150/150/true",
			fast.ProviderCostMicros, summary.TotalCostMicros, summary.HasCost)
	}

	if len(summary.Days) != 2 {
		t.Fatalf("days = %d, want 2 (%+v)", len(summary.Days), summary.Days)
	}
	first := summary.Days[0]
	if first.Day != "2026-12-01" || first.TotalTokens != 45 {
		t.Errorf("first day = %+v, want 45 tokens", first)
	}
	if len(first.Models) != 2 || first.Models[0].ModelAlias != "deep" || first.Models[1].ModelAlias != "fast" {
		t.Errorf("day models = %+v, want deep then fast", first.Models)
	}
	if first.Models[0].Tokens != 27 || first.Models[1].Tokens != 18 {
		t.Errorf("day model tokens = %+v, want 27/18", first.Models)
	}
	if summary.MaxDayTokens != 45 {
		t.Errorf("max day tokens = %d, want 45", summary.MaxDayTokens)
	}
}

func TestSummarizeUsageEmptyAndCostless(t *testing.T) {
	empty := SummarizeUsage(nil)
	if len(empty.Models) != 0 || len(empty.Days) != 0 || empty.MaxDayTokens != 0 || empty.HasCost {
		t.Fatalf("empty summary = %+v, want zero value", empty)
	}

	costless := SummarizeUsage([]UsageDaily{{Day: "2026-12-01", ModelAlias: "fast", InputTokens: 3}})
	if costless.HasCost {
		t.Error("HasCost = true with no reported cost")
	}
	if costless.Models[0].AverageTokensPerDay() != 3 {
		t.Errorf("average = %v, want 3", costless.Models[0].AverageTokensPerDay())
	}
}
