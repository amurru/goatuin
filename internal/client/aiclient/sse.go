// Package aiclient talks to an Atuin AI server: it sends chat turns and
// decodes the server-sent event stream, lists the model catalog, and persists
// the chosen model alias.
//
// It ports upstream client/src/stream.rs and models.rs. The wire vocabulary
// shared with the server lives in internal/protocol/wire.
package aiclient

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"

	"github.com/amurru/goatuin/internal/protocol/wire"
)

// Frame is one event from the chat stream.
type Frame interface {
	isFrame()
}

// SessionIdentity is the session ID from the response header. It arrives
// before any streamed content and may be the only identity a cancelled turn
// ever sees.
type SessionIdentity string

// TextChunk is a text delta.
type TextChunk string

// ToolCall is a tool invocation from the server. Input is the raw JSON object
// the tool parser reads.
type ToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// ToolResult is a server-side tool result delivered inline.
type ToolResult struct {
	ToolUseID     string
	Content       string
	IsError       bool
	Remote        bool
	ContentLength *int
}

// StatusChanged is a processing status indicator ("thinking", "searching",
// "processing", "waiting_for_tools").
type StatusChanged string

// Done is the terminal stream frame carrying the server-assigned session ID.
type Done struct {
	SessionID string
}

// StreamError is the terminal error frame.
type StreamError struct {
	Message string
}

func (SessionIdentity) isFrame() {}
func (TextChunk) isFrame()       {}
func (ToolCall) isFrame()        {}
func (ToolResult) isFrame()      {}
func (StatusChanged) isFrame()   {}
func (Done) isFrame()            {}
func (StreamError) isFrame()     {}

// Decoder reads SSE frames from a chat response. It is the upstream
// `eventsource_stream` loop: comments (keepalives) are ignored, `event` and
// `data` fields accumulate until a blank line, and unknown event types are
// skipped.
type Decoder struct {
	reader *bufio.Reader
}

// NewDecoder reads frames from r.
func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{reader: bufio.NewReader(r)}
}

// Next returns the next frame, or io.EOF when the stream ends. Malformed JSON
// in a content frame is skipped, matching upstream's `if let Ok(json)`
// handling; a malformed done frame yields Done with an empty session ID and a
// malformed error frame yields the raw data as its message.
func (d *Decoder) Next() (Frame, error) {
	var event string
	var data []string

	for {
		line, readErr := d.reader.ReadString('\n')
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")

		if line == "" {
			if readErr != nil && readErr != io.EOF {
				return nil, readErr
			}
			// A blank line (or EOF after the last line) dispatches what
			// accumulated. An empty event with no data is just a stray blank.
			if event != "" || len(data) > 0 {
				name := event
				payload := strings.Join(data, "\n")
				event, data = "", nil
				if frame := classify(name, payload); frame != nil {
					return frame, nil
				}
			}
			if readErr == io.EOF {
				return nil, io.EOF
			}
			continue
		}

		if strings.HasPrefix(line, ":") {
			// Comment, including the server's `: keepalive` heartbeats.
			if readErr == io.EOF {
				return nil, io.EOF
			}
			continue
		}

		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		}

		if readErr == io.EOF {
			// An unterminated event is discarded, as the SSE spec does.
			return nil, io.EOF
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// classify maps one dispatched SSE event to a frame, or nil when the event is
// unknown or its payload malformed.
func classify(event, payload string) Frame {
	switch event {
	case wire.EventText:
		var content wire.Text
		if err := json.Unmarshal([]byte(payload), &content); err == nil {
			return TextChunk(content.Content)
		}
	case wire.EventToolCall:
		var call struct {
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal([]byte(payload), &call); err == nil {
			input := call.Input
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			return ToolCall{ID: call.ID, Name: call.Name, Input: input}
		}
	case wire.EventToolResult:
		var result wire.ToolResult
		if err := json.Unmarshal([]byte(payload), &result); err == nil {
			return ToolResult{
				ToolUseID:     result.ToolUseID,
				Content:       result.Content,
				IsError:       result.IsError,
				Remote:        result.Remote,
				ContentLength: result.ContentLength,
			}
		}
	case wire.EventStatus:
		var status wire.Status
		if err := json.Unmarshal([]byte(payload), &status); err == nil {
			return StatusChanged(status.State)
		}
	case wire.EventDone:
		var done wire.Done
		if err := json.Unmarshal([]byte(payload), &done); err != nil {
			return Done{}
		}
		return Done{SessionID: done.SessionID}
	case wire.EventError:
		var streamErr wire.Error
		if err := json.Unmarshal([]byte(payload), &streamErr); err != nil {
			return StreamError{Message: payload}
		}
		return StreamError{Message: streamErr.Message}
	}
	return nil
}
