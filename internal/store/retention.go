package store

// Retention (blueprint 3.7/P3-02): request history is capped by rows and age,
// raw usage is aged out after its daily aggregate is rolled up, and the whole
// sweep runs at boot plus once a day. The policy is a value so an operator
// setting can replace the constants later without touching callers; the
// defaults below are the blueprint's numbers.

import (
	"context"
	"log/slog"
	"time"
)

const (
	// DefaultRequestLogMaxRows caps request_log at the 10,000 newest rows.
	DefaultRequestLogMaxRows = 10000
	// DefaultRequestLogMaxAge drops request rows older than 30 days.
	DefaultRequestLogMaxAge = 30 * 24 * time.Hour
	// DefaultUsageRawMaxAge drops raw usage_events older than 90 days; their
	// daily aggregates survive in usage_daily.
	DefaultUsageRawMaxAge = 90 * 24 * time.Hour
	// RetentionInterval is the daily sweep cadence.
	RetentionInterval = 24 * time.Hour
)

// RetentionPolicy is the tunable retention window. Zero fields disable that
// rule (used by tests); DefaultRetentionPolicy returns the blueprint values.
type RetentionPolicy struct {
	RequestLogMaxRows int
	RequestLogMaxAge  time.Duration
	UsageRawMaxAge    time.Duration
}

// DefaultRetentionPolicy returns the blueprint's retention numbers.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		RequestLogMaxRows: DefaultRequestLogMaxRows,
		RequestLogMaxAge:  DefaultRequestLogMaxAge,
		UsageRawMaxAge:    DefaultUsageRawMaxAge,
	}
}

// RetentionResult reports what one sweep did. It is also what the sweep logs -
// every prune logs its counts, including zeroes, so a silent retention job is
// distinguishable from a missing one.
type RetentionResult struct {
	RequestLogDeleted   int64
	UsageEventsRolledUp int64
	UsageEventsDeleted  int64
}

// RunRetention prunes once immediately (the boot sweep) and then every
// interval until ctx is cancelled. It is best-effort: a failed sweep is
// logged and the loop continues. interval <= 0 selects RetentionInterval.
func RunRetention(ctx context.Context, retainer Retainer, policy RetentionPolicy, logger *slog.Logger, interval time.Duration) {
	if retainer == nil {
		return
	}
	if interval <= 0 {
		interval = RetentionInterval
	}

	prune := func() {
		result, err := retainer.Prune(ctx, policy)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if logger != nil {
				logger.Warn("store retention failed", "error", err)
			}
			return
		}
		if logger != nil {
			logger.Info("store retention pruned",
				"request_log_deleted", result.RequestLogDeleted,
				"usage_events_rolled_up", result.UsageEventsRolledUp,
				"usage_events_deleted", result.UsageEventsDeleted,
			)
		}
	}

	prune()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prune()
		}
	}
}
