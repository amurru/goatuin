package sqlite

// Request log and turn rows (store.RequestLog), plus request_log retention.

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

const (
	// defaultListLimit is ListRecent's page size when the filter asks for none.
	defaultListLimit = 50
	// maxListLimit caps one page.
	maxListLimit = 500
)

// InsertRequest starts one request_log row and returns its ID.
func (s *Store) InsertRequest(ctx context.Context, request store.RequestRecord) (int64, error) {
	defer s.observeWrite(time.Now())
	startedAt := request.StartedAt
	if startedAt.IsZero() {
		startedAt = s.now()
	}
	result, err := s.write.ExecContext(ctx,
		`INSERT INTO request_log
		   (trace_id, session_id, invocation_id, model_alias, model_id, protocol,
		    client_version, route, started_at, prompt_sha256, request_payload)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		request.TraceID, request.SessionID, request.InvocationID,
		request.ModelAlias, request.ModelID, request.Protocol,
		request.ClientVersion, request.Route, millis(startedAt),
		request.PromptSHA256, request.RequestPayload,
	)
	if err != nil {
		return 0, wrap("insert request", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, wrap("insert request id", err)
	}
	return id, nil
}

// InsertTurn appends one turns row to a request.
func (s *Store) InsertTurn(ctx context.Context, turn store.TurnRecord) error {
	defer s.observeWrite(time.Now())
	var ttft any
	if turn.TTFTms != nil {
		ttft = *turn.TTFTms
	}
	_, err := s.write.ExecContext(ctx,
		`INSERT INTO turns
		   (request_id, iteration, llm_duration_ms, ttft_ms, tool_names_json,
		    input_tokens, output_tokens, cached_tokens, cache_creation_tokens)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		turn.RequestID, turn.Iteration, turn.LlmDurationMs, ttft,
		toolNamesJSON(turn.ToolNames),
		turn.InputTokens, turn.OutputTokens, turn.CachedTokens, turn.CacheCreationTokens,
	)
	if err != nil {
		return wrap("insert turn", err)
	}
	return nil
}

// FinalizeRequest completes one request_log row at Outcome time.
func (s *Store) FinalizeRequest(ctx context.Context, id int64, final store.RequestFinal) error {
	defer s.observeWrite(time.Now())
	var ttft any
	if final.TTFTms != nil {
		ttft = *final.TTFTms
	}
	result, err := s.write.ExecContext(ctx,
		`UPDATE request_log
		    SET outcome = ?, error_code = ?, error_detail = ?, duration_ms = ?,
		        ttft_ms = ?, response_payload = ?
		  WHERE id = ?`,
		final.Outcome, final.ErrorCode, final.ErrorDetail, final.DurationMs,
		ttft, final.ResponsePayload, id,
	)
	if err != nil {
		return wrap("finalize request", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return wrap("finalize request", err)
	}
	if affected == 0 {
		return wrap("finalize request", store.ErrNotFound)
	}
	return nil
}

// ListRecent returns request summaries, newest first.
func (s *Store) ListRecent(ctx context.Context, filter store.RequestFilter) ([]store.RequestSummary, error) {
	var query strings.Builder
	query.WriteString(`SELECT id, trace_id, session_id, model_alias, outcome, error_code, started_at, duration_ms
		FROM request_log WHERE 1 = 1`)
	var arguments []any
	if filter.SessionID != "" {
		query.WriteString(` AND session_id = ?`)
		arguments = append(arguments, filter.SessionID)
	}
	if filter.ModelAlias != "" {
		query.WriteString(` AND model_alias = ?`)
		arguments = append(arguments, filter.ModelAlias)
	}
	if filter.Outcome != "" {
		query.WriteString(` AND outcome = ?`)
		arguments = append(arguments, filter.Outcome)
	}
	if filter.ErrorCode != "" {
		query.WriteString(` AND error_code = ?`)
		arguments = append(arguments, filter.ErrorCode)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query.WriteString(` ORDER BY id DESC LIMIT ? OFFSET ?`)
	arguments = append(arguments, limit, offset)

	rows, err := s.read.QueryContext(ctx, query.String(), arguments...)
	if err != nil {
		return nil, wrap("list requests", err)
	}
	defer rows.Close()

	var summaries []store.RequestSummary
	for rows.Next() {
		var (
			summary   store.RequestSummary
			startedAt int64
		)
		if err := rows.Scan(
			&summary.ID, &summary.TraceID, &summary.SessionID, &summary.ModelAlias,
			&summary.Outcome, &summary.ErrorCode, &startedAt, &summary.DurationMs,
		); err != nil {
			return nil, wrap("list requests", err)
		}
		summary.StartedAt = fromMillis(startedAt)
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list requests", err)
	}
	return summaries, nil
}

// GetRequest returns one request with its turn timeline.
func (s *Store) GetRequest(ctx context.Context, id int64) (store.RequestDetail, error) {
	var (
		detail    store.RequestDetail
		startedAt int64
		ttft      sql.NullInt64
	)
	err := s.read.QueryRowContext(ctx,
		`SELECT id, trace_id, session_id, model_alias, outcome, error_code, started_at, duration_ms,
		        invocation_id, model_id, protocol, client_version, route, prompt_sha256, ttft_ms,
		        error_detail, request_payload, response_payload
		   FROM request_log WHERE id = ?`, id,
	).Scan(
		&detail.ID, &detail.TraceID, &detail.SessionID, &detail.ModelAlias,
		&detail.Outcome, &detail.ErrorCode, &startedAt, &detail.DurationMs,
		&detail.InvocationID, &detail.ModelID, &detail.Protocol, &detail.ClientVersion,
		&detail.Route, &detail.PromptSHA256, &ttft, &detail.ErrorDetail,
		&detail.RequestPayload, &detail.ResponsePayload,
	)
	if err != nil {
		return store.RequestDetail{}, wrap("get request", err)
	}
	detail.StartedAt = fromMillis(startedAt)
	if ttft.Valid {
		value := int(ttft.Int64)
		detail.TTFTms = &value
	}

	turns, err := s.requestTurns(ctx, id)
	if err != nil {
		return store.RequestDetail{}, err
	}
	detail.Turns = turns
	return detail, nil
}

// requestTurns loads one request's turn timeline in iteration order.
func (s *Store) requestTurns(ctx context.Context, requestID int64) ([]store.TurnRecord, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT request_id, iteration, llm_duration_ms, ttft_ms, tool_names_json,
		        input_tokens, output_tokens, cached_tokens, cache_creation_tokens
		   FROM turns WHERE request_id = ? ORDER BY iteration, id`, requestID)
	if err != nil {
		return nil, wrap("get request turns", err)
	}
	defer rows.Close()

	var turns []store.TurnRecord
	for rows.Next() {
		var (
			turn     store.TurnRecord
			ttft     sql.NullInt64
			toolJSON string
		)
		if err := rows.Scan(
			&turn.RequestID, &turn.Iteration, &turn.LlmDurationMs, &ttft, &toolJSON,
			&turn.InputTokens, &turn.OutputTokens, &turn.CachedTokens, &turn.CacheCreationTokens,
		); err != nil {
			return nil, wrap("get request turns", err)
		}
		if ttft.Valid {
			value := int(ttft.Int64)
			turn.TTFTms = &value
		}
		turn.ToolNames = decodeToolNames(toolJSON)
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("get request turns", err)
	}
	return turns, nil
}

// pruneRequestLog applies the age and row-count caps and returns the deleted
// row count. Turns follow their request through the foreign key cascade.
func (s *Store) pruneRequestLog(ctx context.Context, now time.Time, policy store.RetentionPolicy) (int64, error) {
	defer s.observeWrite(time.Now())
	var deleted int64

	if policy.RequestLogMaxAge > 0 {
		result, err := s.write.ExecContext(ctx,
			`DELETE FROM request_log WHERE started_at < ?`, millis(now.Add(-policy.RequestLogMaxAge)))
		if err != nil {
			return deleted, wrap("prune request log by age", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return deleted, wrap("prune request log by age", err)
		}
		deleted += count
	}

	if policy.RequestLogMaxRows > 0 {
		result, err := s.write.ExecContext(ctx,
			`DELETE FROM request_log WHERE id NOT IN (
				SELECT id FROM request_log ORDER BY id DESC LIMIT ?)`, policy.RequestLogMaxRows)
		if err != nil {
			return deleted, wrap("prune request log by rows", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return deleted, wrap("prune request log by rows", err)
		}
		deleted += count
	}

	return deleted, nil
}

// toolNamesJSON encodes the tool-name sequence for turns.tool_names_json.
func toolNamesJSON(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// decodeToolNames decodes turns.tool_names_json; malformed values degrade to
// no names rather than failing the read.
func decodeToolNames(encoded string) []string {
	if encoded == "" || encoded == "[]" {
		return nil
	}
	var names []string
	if err := json.Unmarshal([]byte(encoded), &names); err != nil {
		return nil
	}
	return names
}
