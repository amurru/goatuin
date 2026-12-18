package aiclient

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/httpapi/sse"
)

func collect(t *testing.T, r io.Reader) []Frame {
	t.Helper()
	decoder := NewDecoder(r)
	var frames []Frame
	for {
		frame, err := decoder.Next()
		if errors.Is(err, io.EOF) {
			return frames
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		frames = append(frames, frame)
	}
}

func TestDecoderFrames(t *testing.T) {
	cases := map[string]struct {
		input string
		want  []Frame
	}{
		"text": {
			"event: text\ndata: {\"content\":\"hello\"}\n\n",
			[]Frame{TextChunk("hello")},
		},
		"tool call": {
			"event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"read_file\",\"input\":{\"path\":\"a.go\",\"line_offset\":3}}\n\n",
			[]Frame{ToolCall{ID: "c1", Name: "read_file", Input: []byte(`{"path":"a.go","line_offset":3}`)}},
		},
		"tool call without input": {
			"event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"}\n\n",
			[]Frame{ToolCall{ID: "c1", Name: "suggest_command", Input: []byte(`{}`)}},
		},
		"tool result": {
			"event: tool_result\ndata: {\"tool_use_id\":\"c1\",\"content\":\"ok\",\"is_error\":false,\"remote\":true,\"content_length\":12}\n\n",
			[]Frame{ToolResult{ToolUseID: "c1", Content: "ok", Remote: true, ContentLength: intPtr(12)}},
		},
		"status": {
			"event: status\ndata: {\"state\":\"thinking\"}\n\n",
			[]Frame{StatusChanged("thinking")},
		},
		"done": {
			"event: done\ndata: {\"session_id\":\"sid\",\"usage\":{\"input_tokens\":1}}\n\n",
			[]Frame{Done{SessionID: "sid"}},
		},
		"error": {
			"event: error\ndata: {\"message\":\"boom\",\"code\":\"internal_error\"}\n\n",
			[]Frame{StreamError{Message: "boom"}},
		},
		"error with raw data": {
			"event: error\ndata: not json\n\n",
			[]Frame{StreamError{Message: "not json"}},
		},
		"malformed done": {
			"event: done\ndata: nope\n\n",
			[]Frame{Done{}},
		},
		"keepalive comments": {
			": keepalive\n\nevent: text\ndata: {\"content\":\"a\"}\n\n: keepalive\n\n",
			[]Frame{TextChunk("a")},
		},
		"multiline data": {
			"event: text\ndata: {\"content\":\ndata: \"hi\"}\n\n",
			[]Frame{TextChunk("hi")},
		},
		"CRLF": {
			"event: text\r\ndata: {\"content\":\"a\"}\r\n\r\n",
			[]Frame{TextChunk("a")},
		},
		"unknown event skipped": {
			"event: credits\ndata: {\"x\":1}\n\nevent: text\ndata: {\"content\":\"a\"}\n\n",
			[]Frame{TextChunk("a")},
		},
		"malformed text skipped": {
			"event: text\ndata: nope\n\nevent: text\ndata: {\"content\":\"a\"}\n\n",
			[]Frame{TextChunk("a")},
		},
		"unterminated event discarded": {
			"event: text\ndata: {\"content\":\"a\"}",
			nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := collect(t, strings.NewReader(tc.input)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("frames = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestDecoderByteAtATime(t *testing.T) {
	input := "event: text\ndata: {\"content\":\"split\"}\n\n: keepalive\n\nevent: done\ndata: {\"session_id\":\"s\"}\n\n"
	want := []Frame{TextChunk("split"), Done{SessionID: "s"}}
	if got := collect(t, iotest.OneByteReader(strings.NewReader(input))); !reflect.DeepEqual(got, want) {
		t.Fatalf("frames = %#v, want %#v", got, want)
	}
}

// TestDecoderReadsServerEncoder is the cross-check: every frame the server
// writes decodes back to the matching client frame.
func TestDecoderReadsServerEncoder(t *testing.T) {
	var stream bytes.Buffer
	write := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write(sse.SendText(&stream, "hi <there>"))
	write(sse.SendStatus(&stream, "searching"))
	write(sse.SendToolCall(&stream, turn.ToolCall{ID: "c1", Name: "read_file", Input: map[string]any{"path": "a.go"}}))
	write(sse.SendToolResult(&stream, turn.ToolResult{ID: "c1", Result: "contents", IsError: true}))
	write(sse.SendError(&stream, "boom", ""))
	write(sse.SendDone(&stream, "session-1", usage.Usage{InputTokens: 3}))

	got := collect(t, &stream)
	want := []Frame{
		TextChunk("hi <there>"),
		StatusChanged("searching"),
		ToolCall{ID: "c1", Name: "read_file", Input: []byte(`{"path":"a.go"}`)},
		ToolResult{ToolUseID: "c1", Content: "contents", IsError: true},
		StreamError{Message: "boom"},
		Done{SessionID: "session-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("frames = %#v, want %#v", got, want)
	}
}

func intPtr(value int) *int { return &value }
