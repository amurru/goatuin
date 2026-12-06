package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/engine/turn"
)

func sinkRecorder() *recordingRecorder { return &recordingRecorder{} }

func TestSSESinkRecordsFramesAndRedactsInspectorPayload(t *testing.T) {
	recorder := sinkRecorder()
	wire := httptest.NewRecorder()
	sink := newSSESink(wire, "session-1", recorder, func(value string) string {
		return strings.ReplaceAll(value, "secret", "[REDACTED]")
	}, func() time.Time { return fixedNow() }, framePayloadLimit)

	sink.SendStatus("processing")
	sink.SendText("the secret value")
	sink.SendDone(usage.Usage{InputTokens: 1})
	sink.HostEffect(driver.HostEvent{Kind: "trace"})

	frames := recorder.frames
	if len(frames) != 3 {
		t.Fatalf("frame count = %d, want 3 (HostEffect must not record a frame)", len(frames))
	}
	wantTypes := []string{"status", "text", "done"}
	for index, want := range wantTypes {
		if frames[index].Type != want {
			t.Fatalf("frame[%d].Type = %q, want %q", index, frames[index].Type, want)
		}
		if !frames[index].Delivered {
			t.Fatalf("frame[%d].Delivered = false, want true", index)
		}
		if !frames[index].At.Equal(fixedNow()) {
			t.Fatalf("frame[%d].At = %v, want %v", index, frames[index].At, fixedNow())
		}
	}
	if strings.Contains(frames[1].Payload, "secret") {
		t.Fatalf("recorded payload was not redacted: %q", frames[1].Payload)
	}
	if !strings.Contains(frames[1].Payload, "[REDACTED]") {
		t.Fatalf("recorded payload = %q, want the redaction marker", frames[1].Payload)
	}
	// Redaction is inspector-only: the wire still carries the model's text.
	if !strings.Contains(wire.Body.String(), "secret") {
		t.Fatalf("wire body = %q, want the unredacted text", wire.Body.String())
	}
}

func TestSSESinkTruncatesRecordedPayload(t *testing.T) {
	recorder := sinkRecorder()
	sink := newSSESink(httptest.NewRecorder(), "session-1", recorder, nil, fixedNow, framePayloadLimit)

	sink.SendText(strings.Repeat("a", framePayloadLimit*2))

	if len(recorder.frames) != 1 {
		t.Fatalf("frame count = %d, want 1", len(recorder.frames))
	}
	payload := recorder.frames[0].Payload
	if len(payload) > framePayloadLimit {
		t.Fatalf("payload length = %d, want <= %d", len(payload), framePayloadLimit)
	}
	if !strings.HasSuffix(payload, "...[truncated]") {
		t.Fatalf("payload = %q, want a truncation marker", payload)
	}
}

func TestSSESinkUsesConfiguredPayloadLimit(t *testing.T) {
	recorder := sinkRecorder()
	sink := newSSESink(httptest.NewRecorder(), "session-1", recorder, nil, fixedNow, 64)

	sink.SendText(strings.Repeat("a", 500))

	if len(recorder.frames) != 1 {
		t.Fatalf("frame count = %d, want 1", len(recorder.frames))
	}
	payload := recorder.frames[0].Payload
	if len(payload) > 64 {
		t.Fatalf("payload length = %d, want <= configured 64", len(payload))
	}
	if !strings.HasSuffix(payload, "...[truncated]") {
		t.Fatalf("payload = %q, want a truncation marker", payload)
	}
}

func TestSSESinkMarksDisconnectAndStopsSending(t *testing.T) {
	recorder := sinkRecorder()
	sink := newSSESink(&failingWriter{}, "session-1", recorder, nil, fixedNow, framePayloadLimit)

	sink.SendText("first")
	sink.SendText("second")

	if len(recorder.frames) != 1 {
		t.Fatalf("frame count = %d, want 1 (later sends no-op after a failed write)", len(recorder.frames))
	}
	if recorder.frames[0].Delivered {
		t.Fatal("failed write was recorded as delivered")
	}
}

func TestSSESinkRecordsOneFramePerToolResult(t *testing.T) {
	recorder := sinkRecorder()
	sink := newSSESink(httptest.NewRecorder(), "session-1", recorder, nil, fixedNow, framePayloadLimit)

	sink.SendToolResults([]turn.ToolResult{
		{ID: "call-1", Name: "web_search", Result: "one"},
		{ID: "call-2", Name: "web_search", Result: "two"},
	})

	if len(recorder.frames) != 2 {
		t.Fatalf("frame count = %d, want 2", len(recorder.frames))
	}
	for _, frame := range recorder.frames {
		if frame.Type != "tool_result" {
			t.Fatalf("frame type = %q, want tool_result", frame.Type)
		}
	}
}

func TestSSESinkKeepaliveIsByteExact(t *testing.T) {
	wire := httptest.NewRecorder()
	sink := newSSESink(wire, "session-1", nil, nil, time.Now, framePayloadLimit)

	sink.SendKeepalive()

	if got := wire.Body.String(); got != driver.KeepaliveComment {
		t.Fatalf("keepalive wire bytes = %q, want %q", got, driver.KeepaliveComment)
	}
	if sink.LastWrite().IsZero() {
		t.Fatal("LastWrite was not updated by the keepalive write")
	}
}

func TestSSESinkSuppressesKeepaliveAfterTerminalFrame(t *testing.T) {
	cases := []struct {
		name   string
		finish func(*sseSink)
	}{
		{name: "done", finish: func(sink *sseSink) { sink.SendDone(usage.Usage{InputTokens: 1}) }},
		{name: "error", finish: func(sink *sseSink) { sink.SendError("boom", "internal_error") }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			wire := httptest.NewRecorder()
			sink := newSSESink(wire, "session-1", nil, nil, time.Now, framePayloadLimit)
			sink.SendStatus("processing")
			testCase.finish(sink)

			before := wire.Body.String()
			sink.SendKeepalive()
			if got := wire.Body.String(); got != before {
				t.Fatalf("keepalive written after %s: %q -> %q", testCase.name, before, got)
			}
		})
	}
}
