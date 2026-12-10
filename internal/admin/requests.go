package admin

// Request/turn inspector pages (P3-06): the paginated, filterable request list
// and the request detail with its turn timeline. The list reads the store
// (request_log); the detail prefers the process-wide in-memory inspector ring
// when it still holds the request (matched by trace id) and falls back to the
// stored row. The ring is filled synchronously on the turn path, so it is the
// only source with a still-running turn's timeline or a turn whose persistence
// events the bounded queue dropped.
//
// The list state (current filter, page, prev/next links) and the parsed frame
// timeline are page-specific, but pageData lives in app.go - which this spec
// does not own - so the inspector pages execute the same parsed templates with
// an embedding payload instead of widening the shared one. Everything still
// renders through html/template's contextual autoescaping: nothing here marks
// content trusted.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/amurru/goatuin/internal/observability/inspector"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// requestsPageSize is one page of the request list.
	requestsPageSize = 50
	// maxRequestID keeps the detail path parameter inside int64.
	maxRequestIDDigits = 18
)

// requestsFilter is the parsed list filter. The query parameter names are part
// of the page contract (the form and the links use the same ones).
type requestsFilter struct {
	SessionID  string
	ModelAlias string
	Outcome    string
	ErrorCode  string
}

// parseRequestsFilter reads the filter from the query string, trimming stray
// whitespace so a pasted value still matches.
func parseRequestsFilter(values url.Values) requestsFilter {
	return requestsFilter{
		SessionID:  strings.TrimSpace(values.Get("session_id")),
		ModelAlias: strings.TrimSpace(values.Get("model")),
		Outcome:    strings.TrimSpace(values.Get("outcome")),
		ErrorCode:  strings.TrimSpace(values.Get("error")),
	}
}

// storeFilter maps the page filter onto the store's query.
func (filter requestsFilter) storeFilter(limit, offset int) store.RequestFilter {
	return store.RequestFilter{
		SessionID:  filter.SessionID,
		ModelAlias: filter.ModelAlias,
		Outcome:    filter.Outcome,
		ErrorCode:  filter.ErrorCode,
		Limit:      limit,
		Offset:     offset,
	}
}

// query encodes the filter plus one page number for a pagination link.
func (filter requestsFilter) query(page int) string {
	values := url.Values{}
	if filter.SessionID != "" {
		values.Set("session_id", filter.SessionID)
	}
	if filter.ModelAlias != "" {
		values.Set("model", filter.ModelAlias)
	}
	if filter.Outcome != "" {
		values.Set("outcome", filter.Outcome)
	}
	if filter.ErrorCode != "" {
		values.Set("error", filter.ErrorCode)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	return values.Encode()
}

// timelineRow is one parsed entry of a stored frame timeline.
type timelineRow struct {
	Time      string
	Type      string
	Payload   string
	Delivered bool
}

// inspectorPageData extends the shared shell payload with the inspector state
// the shell does not carry. Templates only read the fields they use, exactly
// like pageData itself.
type inspectorPageData struct {
	pageData
	Filter          requestsFilter
	Page            int
	HasPrev         bool
	HasNext         bool
	PrevLink        string
	NextLink        string
	Timeline        []timelineRow
	TimelineDropped int
	ToolSequence    []string
	// Live is true when the detail page rendered the in-memory inspector
	// entry (the stored row may lag or never have been completed).
	Live bool
}

// pageNumber parses the ?page= parameter, defaulting to the first page. It is
// capped so (page-1)*pageSize can never overflow.
func pageNumber(values url.Values) int {
	const maxPage = 1 << 20
	page, err := strconv.Atoi(values.Get("page"))
	if err != nil || page < 1 {
		return 1
	}
	if page > maxPage {
		return maxPage
	}
	return page
}

// getRequests renders the paginated request list. One extra row is requested
// to know whether an older page exists without a count query.
func (app *App) getRequests(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Requests")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	values := request.URL.Query()
	filter := parseRequestsFilter(values)
	page := pageNumber(values)
	summaries, err := app.store.ListRecent(request.Context(),
		filter.storeFilter(requestsPageSize+1, (page-1)*requestsPageSize))
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	hasNext := len(summaries) > requestsPageSize
	if hasNext {
		summaries = summaries[:requestsPageSize]
	}
	payload := inspectorPageData{
		pageData: data,
		Filter:   filter,
		Page:     page,
		HasPrev:  page > 1,
		HasNext:  hasNext,
	}
	if payload.HasPrev {
		payload.PrevLink = app.path("/requests") + "?" + filter.query(page-1)
	}
	if payload.HasNext {
		payload.NextLink = app.path("/requests") + "?" + filter.query(page+1)
	}
	payload.Requests = summaries
	app.renderInspector(writer, request, http.StatusOK, "requests", payload)
}

// getRequest renders one request: metadata, the per-turn LLM timeline, the
// tool sequence, the error code and redacted detail, and the stored frame
// timeline (muted frames marked undelivered).
func (app *App) getRequest(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Request")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	raw := request.PathValue("id")
	if len(raw) > maxRequestIDDigits {
		app.renderNotFound(writer, request)
		return
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		app.renderNotFound(writer, request)
		return
	}

	detail, err := app.store.GetRequest(request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			app.renderNotFound(writer, request)
			return
		}
		app.internalError(writer, request, err)
		return
	}

	timeline, dropped := parseTimeline(detail.ResponsePayload)
	payload := inspectorPageData{
		pageData:        data,
		Timeline:        timeline,
		TimelineDropped: dropped,
		ToolSequence:    toolSequence(detail.Turns),
	}
	payload.Request = detail
	if entry, ok := app.ringEntry(detail.TraceID); ok {
		payload.applyRingEntry(entry)
	}
	payload.Title = fmt.Sprintf("Request %d", detail.ID)
	app.renderInspector(writer, request, http.StatusOK, "request", payload)
}

// ringEntry returns the in-memory inspector entry for one request, if the
// ring is wired and still holds it.
func (app *App) ringEntry(traceID string) (inspector.Entry, bool) {
	if app.inspector == nil {
		return inspector.Entry{}, false
	}
	return app.inspector.Lookup(traceID)
}

// applyRingEntry overlays the in-memory inspector entry on the stored detail.
// The ring is authoritative for the frame timeline, the tool sequence, and any
// turn or outcome data the persistence queue has not written (or dropped) yet;
// the stored row remains the metadata source and the fallback.
func (payload *inspectorPageData) applyRingEntry(entry inspector.Entry) {
	payload.Live = true

	payload.Timeline = make([]timelineRow, 0, len(entry.Frames))
	for _, frame := range entry.Frames {
		payload.Timeline = append(payload.Timeline, timelineRow{
			Time:      frame.At.UTC().Format("15:04:05.000"),
			Type:      frame.Type,
			Payload:   frame.Payload,
			Delivered: frame.Delivered,
		})
	}
	payload.TimelineDropped = entry.DroppedFrames

	payload.ToolSequence = make([]string, 0, len(entry.ServerTools))
	for _, tool := range entry.ServerTools {
		payload.ToolSequence = append(payload.ToolSequence, tool.Name)
	}

	if len(payload.Request.Turns) == 0 && len(entry.LlmCalls) > 0 {
		turns := make([]store.TurnRecord, 0, len(entry.LlmCalls))
		for _, call := range entry.LlmCalls {
			turns = append(turns, store.TurnRecord{
				Iteration:           call.Iteration,
				LlmDurationMs:       call.DurationMs,
				TTFTms:              call.TTFTms,
				InputTokens:         call.Usage.InputTokens,
				OutputTokens:        call.Usage.OutputTokens,
				CachedTokens:        call.Usage.CachedTokens,
				CacheCreationTokens: call.Usage.CacheCreationTokens,
			})
		}
		payload.Request.Turns = turns
	}
	if payload.Request.TTFTms == nil {
		for _, call := range entry.LlmCalls {
			if call.TTFTms != nil {
				payload.Request.TTFTms = call.TTFTms
				break
			}
		}
	}
	if entry.Outcome != nil && payload.Request.Outcome == "" {
		payload.Request.Outcome = entry.Outcome.Outcome
		payload.Request.ErrorCode = entry.Outcome.ErrorCode
		payload.Request.ErrorDetail = entry.Outcome.ErrorDetail
		payload.Request.DurationMs = entry.Outcome.DurationMs
	}
	if payload.Request.RequestPayload == "" {
		payload.Request.RequestPayload = entry.Request.RequestPayload
	}
}

// renderInspector executes one inspector template with its extended payload.
// It mirrors render's header discipline (the same content type and no-store
// cache policy); the only difference is the payload type.
func (app *App) renderInspector(writer http.ResponseWriter, request *http.Request, status int, name string, data inspectorPageData) {
	data.Prefix = app.prefix
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	if err := app.templates.ExecuteTemplate(writer, name, data); err != nil {
		app.logger.Error("admin template render failed", "template", name, "error", err, "path", request.URL.Path)
	}
}

// storedTimelineLine is one line of the persistence leg's frame timeline
// (store.RequestRecorder writes this shape).
type storedTimelineLine struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Payload   string `json:"payload"`
	Delivered bool   `json:"delivered"`
	Dropped   int    `json:"dropped"`
}

// parseTimeline decodes the stored response payload into frame rows. The
// persistence leg writes one JSON object per line:
//
//	{"dropped":3}
//	{"time":"15:04:05.000","type":"text","payload":"muted","delivered":false}
//	{"time":"15:04:06.000","type":"tool_call","payload":"web_search","delivered":true}
//
// JSON per line keeps frame boundaries unambiguous: a payload containing
// newlines (ordinary model output) is escaped inside its line and can never
// forge a row. A line that is not JSON (foreign or hand-written data)
// degrades to a payload-only row rather than an error.
func parseTimeline(payload string) ([]timelineRow, int) {
	var (
		rows    []timelineRow
		dropped int
	)
	for _, rawLine := range strings.Split(payload, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if line == "" {
			continue
		}
		var parsed storedTimelineLine
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			rows = append(rows, timelineRow{Payload: line, Delivered: true})
			continue
		}
		if parsed.Dropped > 0 {
			dropped = parsed.Dropped
			continue
		}
		rows = append(rows, timelineRow{
			Time:      parsed.Time,
			Type:      parsed.Type,
			Payload:   parsed.Payload,
			Delivered: parsed.Delivered,
		})
	}
	return rows, dropped
}

// toolSequence reconstructs the tool-name order from the turn rows. The
// persistence leg records the cumulative sequence on every LlmCall, so the
// longest recorded slice is the complete order; ties keep the first.
func toolSequence(turns []store.TurnRecord) []string {
	var sequence []string
	for _, turn := range turns {
		if len(turn.ToolNames) > len(sequence) {
			sequence = turn.ToolNames
		}
	}
	return sequence
}
