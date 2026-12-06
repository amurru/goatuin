package httpapi

import (
	"bytes"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/httpapi/sse"
	"github.com/amurru/goatuin/internal/instance"
)

// framePayloadLimit is the default inspector per-frame payload cap (4 KiB).
// Frames are diagnostics, not a second copy of the conversation; a bounded
// string keeps a long text delta from exhausting the inspector store. Operators
// can lower it with [inspector].max_payload_bytes; the sink carries the
// resolved value per turn.
const framePayloadLimit = 4 * 1024

// sseSink is the production driver.EventSink: it serializes every wire event
// through internal/httpapi/sse and records one instance.FrameEvent per write.
//
// The driver owns writes (blueprint 3.5), so the sink deliberately has no
// internal locking. A failed write marks the sink disconnected and every later
// send no-ops; the driver learns the transport fact through its own return
// values in P1-06.
type sseSink struct {
	writer       http.ResponseWriter
	sessionID    string
	recorder     instance.TurnRecorder
	redact       func(string) string
	now          func() time.Time
	payloadLimit int
	disconnect   bool
	terminal     bool
	lastWrite    time.Time
}

var _ driver.EventSink = (*sseSink)(nil)
var _ driver.FrameRecordingSink = (*sseSink)(nil)
var _ driver.DisconnectReportingSink = (*sseSink)(nil)
var _ driver.KeepaliveSink = (*sseSink)(nil)

// RecordsFrames implements driver.FrameRecordingSink: this sink records one
// FrameEvent per delivered write, so the driver records only muted commands.
func (*sseSink) RecordsFrames() {}

// Disconnected implements driver.DisconnectReportingSink, letting the driver
// learn about a failed write without inspecting the writer. The driver is the
// only goroutine that writes, so the field needs no lock of its own.
func (s *sseSink) Disconnected() bool { return s.disconnect }

// newSSESink builds the sink for one turn. redact may be nil (no redaction);
// recorder may be nil (no frame recording). The controller supplies the logger
// scrubber's Redact and its fault-isolated recorder wrapper. payloadLimit is the
// resolved [inspector].max_payload_bytes; zero or negative selects the 4 KiB
// default.
func newSSESink(
	writer http.ResponseWriter,
	sessionID string,
	recorder instance.TurnRecorder,
	redact func(string) string,
	now func() time.Time,
	payloadLimit int,
) *sseSink {
	if redact == nil {
		redact = func(value string) string { return value }
	}
	if now == nil {
		now = time.Now
	}
	if payloadLimit <= 0 {
		payloadLimit = framePayloadLimit
	}
	return &sseSink{
		writer:       writer,
		sessionID:    sessionID,
		recorder:     recorder,
		redact:       redact,
		now:          now,
		payloadLimit: payloadLimit,
		lastWrite:    now(),
	}
}

// SendText sends one text delta.
func (s *sseSink) SendText(text string) {
	s.send("text", func(writer *bytes.Buffer) error { return sse.SendText(writer, text) })
}

// SendToolCall sends one completed tool call. The sse sender applies the
// suggest_command safety escalation, so the recorded payload is the escalated
// wire content, not the model's raw input.
func (s *sseSink) SendToolCall(call turn.ToolCall) {
	s.send("tool_call", func(writer *bytes.Buffer) error { return sse.SendToolCall(writer, call) })
}

// SendToolResults sends each server-tool result as its own tool_result frame.
func (s *sseSink) SendToolResults(results []turn.ToolResult) {
	for _, result := range results {
		result := result
		s.send("tool_result", func(writer *bytes.Buffer) error {
			return sse.SendToolResult(writer, result)
		})
	}
}

// SendStatus sends one processing status.
func (s *sseSink) SendStatus(state string) {
	s.send("status", func(writer *bytes.Buffer) error { return sse.SendStatus(writer, state) })
}

// SendDone sends the terminal done frame.
func (s *sseSink) SendDone(u usage.Usage) {
	s.terminal = true
	s.send("done", func(writer *bytes.Buffer) error { return sse.SendDone(writer, s.sessionID, u) })
}

// SendError sends the terminal error frame.
func (s *sseSink) SendError(message, code string) {
	s.terminal = true
	s.send("error", func(writer *bytes.Buffer) error { return sse.SendError(writer, message, code) })
}

// SendKeepalive writes the byte-exact SSE comment frame that keeps a silent
// stream alive through intermediaries. It is never emitted after the terminal
// done/error frame or after a failed write. It shares the sink's serialized
// writer, so a comment cannot interleave with a frame.
func (s *sseSink) SendKeepalive() {
	if s.disconnect || s.terminal {
		return
	}
	if _, err := s.writer.Write([]byte(driver.KeepaliveComment)); err != nil {
		s.disconnect = true
		return
	}
	if flusher, ok := s.writer.(http.Flusher); ok {
		flusher.Flush()
	}
	s.lastWrite = s.now()
}

// LastWrite implements driver.KeepaliveSink: the time of the most recent byte
// written for this turn. The driver's keepalive policy re-reads it on every
// tick, so any wire frame postpones the next comment.
func (s *sseSink) LastWrite() time.Time { return s.lastWrite }

// HostEffect records no wire frame: host effects are trace/inspect/metrics
// side effects, not client-visible events. The driver (P1-06) owns forwarding
// them to the observer.
func (s *sseSink) HostEffect(driver.HostEvent) {}

// send renders the frame first so the recorded payload is exactly what the
// wire encoder produced (including safety escalation and JSON field order),
// then writes it and records the delivered flag.
func (s *sseSink) send(frameType string, render func(*bytes.Buffer) error) {
	if s.disconnect {
		return
	}

	var frame bytes.Buffer
	if err := render(&frame); err != nil {
		// Rendering failures (a non-serializable tool input) mean nothing
		// reached the socket. Record the attempt as undelivered and keep the
		// turn alive.
		s.record(frameType, "", false)
		return
	}

	payload := framePayload(frame.Bytes())
	_, writeErr := s.writer.Write(frame.Bytes())
	delivered := writeErr == nil
	s.record(frameType, payload, delivered)
	if !delivered {
		s.disconnect = true
		return
	}
	s.lastWrite = s.now()

	if flusher, ok := s.writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

// record emits one FrameEvent. The payload is redacted first, then truncated,
// so a secret that happens to straddle the cap boundary cannot leak its prefix
// after redaction is applied.
func (s *sseSink) record(frameType, payload string, delivered bool) {
	if s.recorder == nil {
		return
	}
	payload = s.redact(payload)
	payload = truncateFramePayload(payload, s.payloadLimit)
	s.recorder.Frame(instance.FrameEvent{
		At:        s.now(),
		Type:      frameType,
		Payload:   payload,
		Delivered: delivered,
	})
}

// framePayload extracts the JSON body from an encoded SSE frame:
// "event: <type>\ndata: <json>\n\n" -> "<json>".
func framePayload(frame []byte) string {
	const marker = "data: "
	index := bytes.Index(frame, []byte(marker))
	if index < 0 {
		return ""
	}
	data := frame[index+len(marker):]
	data = bytes.TrimSuffix(data, []byte("\n\n"))
	return string(data)
}

// truncateFramePayload caps a payload at limit bytes (including the truncation
// marker) without splitting a UTF-8 sequence, so the stored value stays valid
// text.
func truncateFramePayload(payload string, limit int) string {
	const marker = "...[truncated]"
	if limit <= 0 {
		limit = framePayloadLimit
	}
	if len(payload) <= limit {
		return payload
	}
	if limit <= len(marker) {
		// A tiny configured cap cannot fit the marker; keep the byte bound
		// exact rather than exceeding it.
		return marker[:limit]
	}
	cut := limit - len(marker)
	for cut > 0 && !utf8.RuneStart(payload[cut]) {
		cut--
	}
	return payload[:cut] + marker
}
