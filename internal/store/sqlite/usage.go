package sqlite

// Usage event rows and the daily aggregate (store.UsageEvents), plus the
// usage half of retention: raw events older than the window are summed into
// usage_daily and deleted in one transaction, so a crash can never both keep
// and lose a token count.

import (
	"context"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// Insert records one raw usage event.
func (s *Store) Insert(ctx context.Context, event store.UsageEvent) error {
	defer s.observeWrite(time.Now())
	ts := event.TS
	if ts.IsZero() {
		ts = s.now()
	}
	_, err := s.write.ExecContext(ctx,
		`INSERT INTO usage_events
		   (ts, model_alias, input_tokens, output_tokens, cached_tokens, cache_creation_tokens, provider_cost_micros)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		millis(ts), event.ModelAlias, event.InputTokens, event.OutputTokens,
		event.CachedTokens, event.CacheCreationTokens, event.ProviderCostMicros,
	)
	if err != nil {
		return wrap("insert usage event", err)
	}
	return nil
}

// DailyAggregate returns the per-day, per-model totals since the given day
// (UTC): the retained rollup of pruned events plus the still-raw events. The
// two sets are disjoint by construction (retention deletes exactly what it
// rolled up), so the sum never double-counts.
func (s *Store) DailyAggregate(ctx context.Context, since time.Time) ([]store.UsageDaily, error) {
	sinceDay := since.UTC().Format("2006-01-02")
	rows, err := s.read.QueryContext(ctx,
		`SELECT day, model_alias,
		        SUM(input_tokens), SUM(output_tokens), SUM(cached_tokens),
		        SUM(cache_creation_tokens), SUM(request_count), SUM(provider_cost_micros)
		   FROM (
		         SELECT day, model_alias, input_tokens, output_tokens, cached_tokens,
		                cache_creation_tokens, request_count, provider_cost_micros
		           FROM usage_daily
		          WHERE day >= ?
		         UNION ALL
		         SELECT date(ts / 1000, 'unixepoch'), model_alias, input_tokens, output_tokens,
		                cached_tokens, cache_creation_tokens, 1, provider_cost_micros
		           FROM usage_events
		          WHERE date(ts / 1000, 'unixepoch') >= ?
		        )
		  GROUP BY day, model_alias
		  ORDER BY day, model_alias`, sinceDay, sinceDay)
	if err != nil {
		return nil, wrap("daily aggregate", err)
	}
	defer rows.Close()

	var aggregates []store.UsageDaily
	for rows.Next() {
		var aggregate store.UsageDaily
		if err := rows.Scan(
			&aggregate.Day, &aggregate.ModelAlias, &aggregate.InputTokens, &aggregate.OutputTokens,
			&aggregate.CachedTokens, &aggregate.CacheCreationTokens, &aggregate.RequestCount,
			&aggregate.ProviderCostMicros,
		); err != nil {
			return nil, wrap("daily aggregate", err)
		}
		aggregates = append(aggregates, aggregate)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("daily aggregate", err)
	}
	return aggregates, nil
}

// pruneUsage rolls every raw event older than cutoff into usage_daily and
// deletes it, atomically. It returns the rolled-up and deleted row counts.
func (s *Store) pruneUsage(ctx context.Context, cutoff time.Time) (int64, int64, error) {
	defer s.observeWrite(time.Now())
	cutoffMillis := millis(cutoff)

	transaction, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, wrap("prune usage events", err)
	}
	defer func() { _ = transaction.Rollback() }()

	var rolledUp int64
	if err := transaction.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usage_events WHERE ts < ?`, cutoffMillis,
	).Scan(&rolledUp); err != nil {
		return 0, 0, wrap("prune usage events", err)
	}
	if rolledUp == 0 {
		return 0, 0, nil
	}

	if _, err := transaction.ExecContext(ctx,
		`INSERT INTO usage_daily
		   (day, model_alias, input_tokens, output_tokens, cached_tokens,
		    cache_creation_tokens, request_count, provider_cost_micros)
		 SELECT date(ts / 1000, 'unixepoch'), model_alias,
		        SUM(input_tokens), SUM(output_tokens), SUM(cached_tokens),
		        SUM(cache_creation_tokens), COUNT(*), SUM(provider_cost_micros)
		   FROM usage_events
		  WHERE ts < ?
		  GROUP BY 1, 2
		 ON CONFLICT (day, model_alias) DO UPDATE SET
		   input_tokens = input_tokens + excluded.input_tokens,
		   output_tokens = output_tokens + excluded.output_tokens,
		   cached_tokens = cached_tokens + excluded.cached_tokens,
		   cache_creation_tokens = cache_creation_tokens + excluded.cache_creation_tokens,
		   request_count = request_count + excluded.request_count,
		   provider_cost_micros = provider_cost_micros + excluded.provider_cost_micros`,
		cutoffMillis,
	); err != nil {
		return 0, 0, wrap("roll up usage events", err)
	}

	result, err := transaction.ExecContext(ctx,
		`DELETE FROM usage_events WHERE ts < ?`, cutoffMillis)
	if err != nil {
		return 0, 0, wrap("prune usage events", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, 0, wrap("prune usage events", err)
	}

	if err := transaction.Commit(); err != nil {
		return 0, 0, wrap("prune usage events", err)
	}
	return rolledUp, deleted, nil
}
