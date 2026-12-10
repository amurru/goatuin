package store

// Aggregate reads over the store ports (P3-05/P3-10). They add no SQL and no
// driver: everything here is expressed through the interfaces in store.go, so
// every implementation of the seam gets the same answers.

import (
	"context"
	"sort"
	"time"
)

// requestCountPageSize is one ListRecent page while tallying. The request log
// is retention-capped (DefaultRequestLogMaxRows), so a tally is bounded even
// when the whole history has to be walked.
const requestCountPageSize = 500

// RequestCounts is the dashboard's request tally for one window.
type RequestCounts struct {
	// Total is every request row started in the window, finalized or not.
	Total int64
	// Failed is the rows with a terminal non-success outcome (failed,
	// cancelled). In-flight rows (empty outcome) are not failures.
	Failed int64
}

// CountRequestsSince tallies request rows started at or after since by paging
// the RequestLog port newest-first. ListRecent orders by id and started_at is
// written at insert time, so the first row older than since ends the scan; the
// retention row cap bounds the worst case.
func CountRequestsSince(ctx context.Context, log RequestLog, since time.Time) (RequestCounts, error) {
	var counts RequestCounts
	for offset := 0; ; offset += requestCountPageSize {
		page, err := log.ListRecent(ctx, RequestFilter{Limit: requestCountPageSize, Offset: offset})
		if err != nil {
			return RequestCounts{}, err
		}
		for _, summary := range page {
			if summary.StartedAt.Before(since) {
				return counts, nil
			}
			counts.Total++
			if summary.Outcome != "" && summary.Outcome != "success" {
				counts.Failed++
			}
		}
		if len(page) < requestCountPageSize {
			return counts, nil
		}
	}
}

// UsageModelTotal is one model's totals across the selected range.
type UsageModelTotal struct {
	ModelAlias          string
	InputTokens         int
	OutputTokens        int
	CachedTokens        int
	CacheCreationTokens int
	TotalTokens         int
	RequestCount        int
	ProviderCostMicros  int64
	// Days is the number of active days (days with a row for this model).
	Days int
}

// AverageTokensPerDay is total tokens over active days (0 without days).
func (total UsageModelTotal) AverageTokensPerDay() float64 {
	if total.Days == 0 {
		return 0
	}
	return float64(total.TotalTokens) / float64(total.Days)
}

// UsageModelDay is one model's token total on one day: one chart stack
// segment.
type UsageModelDay struct {
	ModelAlias string
	Tokens     int
}

// UsageDayTotal is one calendar day of the series, models in summary order.
type UsageDayTotal struct {
	Day         string
	Models      []UsageModelDay
	TotalTokens int
}

// UsageSummary folds the DailyAggregate rows into the usage page's per-model
// totals and per-day series. Models are ordered by alias and days
// chronologically, so the chart and the legend are stable across renders.
type UsageSummary struct {
	Models          []UsageModelTotal
	Days            []UsageDayTotal
	MaxDayTokens    int
	TotalCostMicros int64
	// HasCost reports whether any row carried a provider-reported cost. A
	// zero ProviderCostMicros is "not reported" (the column defaults to 0),
	// which the page renders as "-" (D25).
	HasCost bool
}

// SummarizeUsage aggregates DailyAggregate rows. Each row is one (day, model)
// bucket; its four token columns add up to the bucket's total.
func SummarizeUsage(rows []UsageDaily) UsageSummary {
	var summary UsageSummary
	modelTotals := make(map[string]*UsageModelTotal)
	modelDays := make(map[string]map[string]struct{})
	dayTotals := make(map[string]*UsageDayTotal)
	dayModels := make(map[string]map[string]int)

	for _, row := range rows {
		tokens := row.InputTokens + row.OutputTokens + row.CachedTokens + row.CacheCreationTokens

		total, ok := modelTotals[row.ModelAlias]
		if !ok {
			total = &UsageModelTotal{ModelAlias: row.ModelAlias}
			modelTotals[row.ModelAlias] = total
			modelDays[row.ModelAlias] = make(map[string]struct{})
		}
		total.InputTokens += row.InputTokens
		total.OutputTokens += row.OutputTokens
		total.CachedTokens += row.CachedTokens
		total.CacheCreationTokens += row.CacheCreationTokens
		total.TotalTokens += tokens
		total.RequestCount += row.RequestCount
		total.ProviderCostMicros += row.ProviderCostMicros
		modelDays[row.ModelAlias][row.Day] = struct{}{}

		day, ok := dayTotals[row.Day]
		if !ok {
			day = &UsageDayTotal{Day: row.Day}
			dayTotals[row.Day] = day
			dayModels[row.Day] = make(map[string]int)
		}
		dayModels[row.Day][row.ModelAlias] += tokens
		day.TotalTokens += tokens

		summary.TotalCostMicros += row.ProviderCostMicros
		if row.ProviderCostMicros != 0 {
			summary.HasCost = true
		}
	}

	aliases := make([]string, 0, len(modelTotals))
	for alias := range modelTotals {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		total := modelTotals[alias]
		total.Days = len(modelDays[alias])
		summary.Models = append(summary.Models, *total)
	}

	days := make([]string, 0, len(dayTotals))
	for day := range dayTotals {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		entry := dayTotals[day]
		for _, alias := range aliases {
			if tokens := dayModels[day][alias]; tokens != 0 {
				entry.Models = append(entry.Models, UsageModelDay{ModelAlias: alias, Tokens: tokens})
			}
		}
		if entry.TotalTokens > summary.MaxDayTokens {
			summary.MaxDayTokens = entry.TotalTokens
		}
		summary.Days = append(summary.Days, *entry)
	}

	return summary
}
