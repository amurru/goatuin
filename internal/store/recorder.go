package store

// Recorder persistence leg (blueprint 3.11/P3-02): the 3.11 TurnRecorder
// events mapped onto the store.
//
//	RequestReceived -> request_log row
//	LlmCall         -> one turns row per event
//	Outcome         -> finalize request_log + one usage_events row
//	Frame           -> in-memory ring only (folded into response_payload)
//	ServerTool      -> in-memory ring only (and the tool-name sequence)
//
// One RequestRecorder maps exactly one request. The 3.11 events after
// RequestReceived carry no request identity, so a single shared recorder could
// not correlate interleaved concurrent requests; the composition constructs a
// fresh RequestRecorder per request instead (Instance.Recorder() is called once
// per request by the controller). Every write is best-effort: failures are
// logged and never returned, and the mapping never blocks beyond the write
// itself - the controller's buffered recorder owns the queue and the drop
// policy, this type only does the synchronous mapping.

// Layering note (recorded in ADR 0014): this package imports internal/instance
// for the 3.11 recorder event types. The blueprint defines that vocabulary in
// instance (3.11), so the persistence adapter must see it. The edge is strictly
// one-way: nothing in instance may import store, or it becomes an import cycle.
import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/amurru/goatuin/internal/instance"
)

const (
	// DefaultMaxPayloadBytes is the inspector.max_payload_bytes default.
	DefaultMaxPayloadBytes = 4096
	// DefaultFrameRingSize bounds one request's in-memory frame timeline. It
	// is the same bound the in-memory inspector ring uses (one shared
	// constant) so the two legs can never disagree about which frames exist.
	DefaultFrameRingSize = instance.DefaultFrameRingSize
	// timelineTruncationMarker marks a frame payload cut by the byte budget.
	timelineTruncationMarker = "...(truncated)"
	// timelineMarkerReserve is the worst-case size of a drop marker line
	// (`{"dropped":N}` plus its newline for any int). Frames are encoded
	// against max-reserve so the newest frame always survives the budget.
	timelineMarkerReserve = 32
)

// RecorderOptions configures the 3.11 -> store mapping.
type RecorderOptions struct {
	// Content is the inspector content policy: "full" (or empty) captures the
	// frame timeline into response_payload, "off" stores metadata only.
	Content string
	// MaxPayloadBytes truncates the captured payload; <= 0 selects the default.
	MaxPayloadBytes int
	// FrameRingSize bounds the in-memory frame ring; <= 0 selects the default.
	FrameRingSize int
	// Clock supplies timestamps for events that carry none; nil selects
	// time.Now.
	Clock func() time.Time
	// Logger receives best-effort write failures; nil discards them.
	Logger *slog.Logger
}

func (options RecorderOptions) normalized() RecorderOptions {
	if options.MaxPayloadBytes <= 0 {
		options.MaxPayloadBytes = DefaultMaxPayloadBytes
	}
	if options.FrameRingSize <= 0 {
		options.FrameRingSize = DefaultFrameRingSize
	}
	if options.Clock == nil {
		options.Clock = func() time.Time { return time.Now().UTC() }
	}
	return options
}

// frame is one ring entry: a FrameEvent or a synthesized ServerTool entry.
type frame struct {
	at        time.Time
	typ       string
	payload   string
	delivered bool
}

// RequestRecorder maps one request's TurnRecorder events onto a Store. It
// implements instance.TurnRecorder; the zero value is not usable, build one
// with NewRequestRecorder.
type RequestRecorder struct {
	mu      sync.Mutex
	store   Store
	options RecorderOptions

	requestID  int64
	startedAt  time.Time
	modelAlias string
	finished   bool

	frames        []frame
	droppedFrames int
	toolNames     []string
	firstTTFT     *int
}

var _ instance.TurnRecorder = (*RequestRecorder)(nil)

// NewRequestRecorder returns the per-request mapper. A nil store maps to
// NoopStore so an unwired recorder is inert instead of panicking.
func NewRequestRecorder(st Store, options RecorderOptions) *RequestRecorder {
	if st == nil {
		st = NewNoop()
	}
	return &RequestRecorder{store: st, options: options.normalized()}
}

// RequestReceived implements instance.TurnRecorder: it starts the request_log
// row.
func (r *RequestRecorder) RequestReceived(event instance.RequestEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.requestID != 0 || r.finished {
		return
	}

	r.startedAt = event.StartedAt
	if r.startedAt.IsZero() {
		r.startedAt = r.options.Clock()
	}
	r.modelAlias = event.ModelAlias

	id, err := r.store.InsertRequest(context.Background(), RequestRecord{
		TraceID:       event.TraceID,
		SessionID:     event.SessionID,
		InvocationID:  event.InvocationID,
		ModelAlias:    event.ModelAlias,
		ModelID:       event.ModelID,
		Protocol:      event.Protocol,
		ClientVersion: event.ClientVersion,
		Route:         event.Route,
		PromptSHA256:  event.PromptSHA256,
		StartedAt:     r.startedAt,
		// The producer bounded the payload already; truncating again at the
		// same bound keeps a direct (non-inspector) caller honest. Redaction
		// is the inspector recorder's job, never done here.
		RequestPayload: truncatePayload(event.RequestPayload, r.options.MaxPayloadBytes),
	})
	if err != nil {
		r.logFailure("insert request", err)
		return
	}
	r.requestID = id
}

// Frame implements instance.TurnRecorder: ring only, no I/O.
func (r *RequestRecorder) Frame(event instance.FrameEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendFrame(frame{
		at:        event.At,
		typ:       event.Type,
		payload:   event.Payload,
		delivered: event.Delivered,
	})
}

// LlmCall implements instance.TurnRecorder: one turns row, plus the aggregate
// usage and first TTFT kept for the Outcome row.
func (r *RequestRecorder) LlmCall(event instance.LlmCallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if event.TTFTms != nil && r.firstTTFT == nil {
		ttft := *event.TTFTms
		r.firstTTFT = &ttft
	}

	if r.requestID == 0 {
		return
	}
	err := r.store.InsertTurn(context.Background(), TurnRecord{
		RequestID:           r.requestID,
		Iteration:           event.Iteration,
		LlmDurationMs:       event.DurationMs,
		TTFTms:              event.TTFTms,
		ToolNames:           append([]string(nil), r.toolNames...),
		InputTokens:         event.Usage.InputTokens,
		OutputTokens:        event.Usage.OutputTokens,
		CachedTokens:        event.Usage.CachedTokens,
		CacheCreationTokens: event.Usage.CacheCreationTokens,
	})
	if err != nil {
		r.logFailure("insert turn", err)
	}
}

// ServerTool implements instance.TurnRecorder: ring only (there is no table
// per tool), and it extends the tool-name sequence turns record.
func (r *RequestRecorder) ServerTool(event instance.ServerToolEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.toolNames = append(r.toolNames, event.Name)
	payload := event.Name
	if event.IsError {
		payload += " (error)"
	}
	r.appendFrame(frame{
		at:        r.options.Clock(),
		typ:       "server_tool",
		payload:   fmt.Sprintf("%s %dms", payload, event.DurationMs),
		delivered: true,
	})
}

// Outcome implements instance.TurnRecorder: it finalizes the request row,
// folds the frame ring into response_payload, and inserts the usage event.
func (r *RequestRecorder) Outcome(event instance.OutcomeEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return
	}
	r.finished = true

	payload := ""
	if r.options.Content != "off" {
		payload = r.renderTimeline(r.options.MaxPayloadBytes)
	}

	if r.requestID != 0 {
		err := r.store.FinalizeRequest(context.Background(), r.requestID, RequestFinal{
			Outcome:         event.Outcome,
			ErrorCode:       event.ErrorCode,
			ErrorDetail:     event.ErrorDetail,
			DurationMs:      event.DurationMs,
			TTFTms:          r.firstTTFT,
			ResponsePayload: payload,
		})
		if err != nil {
			r.logFailure("finalize request", err)
		}
	}

	if r.modelAlias == "" {
		return
	}
	ts := r.startedAt.Add(time.Duration(event.DurationMs) * time.Millisecond)
	if r.startedAt.IsZero() {
		ts = r.options.Clock()
	}
	cost := int64(0)
	if event.Usage.ProviderCost != nil {
		cost = int64(*event.Usage.ProviderCost)
	}
	err := r.store.Insert(context.Background(), UsageEvent{
		TS:                  ts,
		ModelAlias:          r.modelAlias,
		InputTokens:         event.Usage.InputTokens,
		OutputTokens:        event.Usage.OutputTokens,
		CachedTokens:        event.Usage.CachedTokens,
		CacheCreationTokens: event.Usage.CacheCreationTokens,
		ProviderCostMicros:  cost,
	})
	if err != nil {
		r.logFailure("insert usage event", err)
	}
}

// appendFrame pushes one entry into the bounded ring, dropping the oldest.
func (r *RequestRecorder) appendFrame(entry frame) {
	if entry.at.IsZero() {
		entry.at = r.options.Clock()
	}
	if len(r.frames) == r.options.FrameRingSize {
		copy(r.frames, r.frames[1:])
		r.frames = r.frames[:len(r.frames)-1]
		r.droppedFrames++
	}
	r.frames = append(r.frames, entry)
}

// timelineFrame is one line of the persisted frame timeline. The timeline is
// one JSON object per line, not free text: a payload may contain newlines, and
// a line-oriented text format would let model output forge frame rows (a
// payload line shaped like an error or done frame).
type timelineFrame struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Payload   string `json:"payload,omitempty"`
	Delivered bool   `json:"delivered"`
}

// timelineDrop announces frames lost to the ring bound or the byte budget. It
// is a JSON object too, and only exists as a top-level line with no type, so a
// frame payload can never be mistaken for it.
type timelineDrop struct {
	Dropped int `json:"dropped"`
}

// encodeTimelineDrop renders the drop marker line.
func encodeTimelineDrop(dropped int) string {
	encoded, err := json.Marshal(timelineDrop{Dropped: dropped})
	if err != nil {
		return ""
	}
	return string(encoded)
}

// encodeTimelineFrame renders one frame as one JSON line of at most max bytes
// (max <= 0 means no cap). A payload that does not fit is cut on a UTF-8
// boundary and marked, so one huge frame cannot crowd out the terminal frames.
func encodeTimelineFrame(entry frame, max int) string {
	view := timelineFrame{
		Time:      entry.at.UTC().Format("15:04:05.000"),
		Type:      entry.typ,
		Payload:   entry.payload,
		Delivered: entry.delivered,
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return ""
	}
	if max <= 0 || len(encoded) <= max {
		return string(encoded)
	}

	// Binary-search the longest prefix whose encoded line fits. Escaping can
	// expand a payload (a quote becomes \" etc.), so the raw prefix length is
	// not the encoded length; the search measures the real encoding.
	best := -1
	low, high := 0, len(entry.payload)
	for low <= high {
		mid := (low + high) / 2
		view.Payload = entry.payload[:mid]
		if mid < len(entry.payload) {
			view.Payload += timelineTruncationMarker
		}
		encoded, err = json.Marshal(view)
		if err == nil && len(encoded) <= max {
			best = mid
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	if best < 0 {
		// Even the marked metadata does not fit: keep the metadata alone.
		view.Payload = ""
		encoded, _ = json.Marshal(view)
		return string(encoded)
	}
	for best > 0 && !utf8.RuneStart(entry.payload[best]) {
		best--
	}
	view.Payload = entry.payload[:best]
	if best < len(entry.payload) {
		view.Payload += timelineTruncationMarker
	}
	encoded, _ = json.Marshal(view)
	return string(encoded)
}

// renderTimeline renders the ring as the frame timeline stored in
// request_log.response_payload at Outcome time: one JSON object per line,
// capped at max bytes. The budget is spent from the newest frame backwards
// because the terminal done/error frame is emitted last - a cut must lose the
// oldest frames, never the tail - and any cut is announced by a drop marker.
func (r *RequestRecorder) renderTimeline(max int) string {
	if len(r.frames) == 0 && r.droppedFrames == 0 {
		return ""
	}
	if max <= 0 {
		max = DefaultMaxPayloadBytes
	}
	// Leave room for the drop marker before encoding, so even a frame whose
	// payload would fill the whole budget cannot push the terminal frame out.
	frameCap := max - timelineMarkerReserve
	if frameCap <= 0 {
		frameCap = max
	}
	lines := make([]string, 0, len(r.frames))
	for _, entry := range r.frames {
		lines = append(lines, encodeTimelineFrame(entry, frameCap))
	}

	// Reserve the marker before admitting each frame so the announcement of a
	// cut is always within the budget it describes.
	used := 0
	keep := len(lines)
	for keep > 0 {
		dropped := r.droppedFrames + keep - 1
		reserve := 0
		if dropped > 0 {
			reserve = len(encodeTimelineDrop(dropped)) + 1
		}
		lineLen := len(lines[keep-1]) + 1
		if used+lineLen+reserve > max {
			break
		}
		used += lineLen
		keep--
	}

	dropped := r.droppedFrames + keep
	var out strings.Builder
	if dropped > 0 {
		marker := encodeTimelineDrop(dropped)
		if len(marker) > max {
			marker = marker[:max] // the marker is ASCII
		}
		out.WriteString(marker)
		out.WriteString("\n")
	}
	for _, line := range lines[keep:] {
		out.WriteString(line)
		out.WriteString("\n")
	}
	return out.String()
}

// logFailure reports one best-effort write failure.
func (r *RequestRecorder) logFailure(operation string, err error) {
	if r.options.Logger == nil {
		return
	}
	r.options.Logger.Warn("inspector recorder write failed", "operation", operation, "error", err)
}

// truncatePayload cuts value to at most max bytes on a UTF-8 boundary and
// marks the cut. The result never exceeds max. max <= 0 keeps the value
// unchanged.
func truncatePayload(value string, max int) string {
	if max <= 0 || len(value) <= max {
		return value
	}
	marker := "\n...(truncated)"
	if max <= len(marker) {
		return marker[:max]
	}
	cut := max - len(marker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + marker
}
