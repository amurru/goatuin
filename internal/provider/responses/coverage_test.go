package responses

import (
	"strings"
	"testing"

	enginestream "github.com/amurru/goatuin/internal/engine/stream"
)

// Defensive-branch coverage for the Responses adapter: redacted formatting,
// malformed deltas, and shape failures that the fixture suite never emits.

func TestOptionsFormattingRedactsSecrets(t *testing.T) {
	key := "sk-live-test-key"
	port := 443
	query := "api-version=2024"
	options, err := NewOptions("https://example.com/v1", &key,
		[]Header{{Name: "Authorization", Value: "Bearer " + key}}, nil, "m")
	if err != nil {
		t.Fatalf("NewOptions error = %v", err)
	}
	options.Port = &port
	options.Query = &query
	options.Reasoning = &Reasoning{Effort: "low", Summary: "auto"}

	for _, formatted := range []string{
		strings.TrimSpace(strings.Join(strings.Fields(options.String()), " ")),
		strings.TrimSpace(strings.Join(strings.Fields(options.GoString()), " ")),
	} {
		if strings.Contains(formatted, key) {
			t.Fatalf("formatted options leak the key: %q", formatted)
		}
	}
	for _, want := range []string{"Authorization", "example.com", "m1"}[:2] {
		if !strings.Contains(options.String(), want) {
			t.Fatalf("String() = %q, want it to mention %q", options.String(), want)
		}
	}
	if !strings.Contains(options.String(), "port:443") || !strings.Contains(options.String(), "low/auto") {
		t.Fatalf("String() = %q, want port and reasoning branches", options.String())
	}
}

func TestTextDeltaShapeFailures(t *testing.T) {
	// Non-string delta is a shape failure, not a silent skip.
	events := pushPayloads(t, `{"type":"response.output_text.delta","delta":42}`)
	failed, ok := events[len(events)-1].(enginestream.StreamFailed)
	if !ok {
		t.Fatalf("events = %#v, want a terminal StreamFailed", events)
	}
	if _, ok := failed.Error.(enginestream.StreamProcessingFailed); !ok {
		t.Fatalf("error = %#v, want StreamProcessingFailed", failed.Error)
	}

	// Empty and absent deltas produce no events and no failure.
	if events := pushPayloads(t,
		`{"type":"response.output_text.delta","delta":""}`,
		`{"type":"response.reasoning_summary_text.delta"}`,
	); len(events) != 0 {
		t.Fatalf("events = %#v, want none for empty/absent deltas", events)
	}

	// Non-string reasoning delta fails the same way.
	events = pushPayloads(t, `{"type":"response.reasoning_summary_text.delta","delta":true}`)
	if _, ok := events[len(events)-1].(enginestream.StreamFailed); !ok {
		t.Fatalf("events = %#v, want a terminal StreamFailed", events)
	}
}

func TestOutputItemAddedShapeFailures(t *testing.T) {
	// Missing and non-map items are shape failures.
	for _, payload := range []string{
		`{"type":"response.output_item.added","output_index":0}`,
		`{"type":"response.output_item.added","output_index":0,"item":42}`,
	} {
		events := pushPayloads(t, payload)
		failed, ok := events[len(events)-1].(enginestream.StreamFailed)
		if !ok {
			t.Fatalf("payload %s: events = %#v, want StreamFailed", payload, events)
		}
		if _, ok := failed.Error.(enginestream.StreamProcessingFailed); !ok {
			t.Fatalf("payload %s: error = %#v, want StreamProcessingFailed", payload, failed.Error)
		}
	}

	// Non-function_call items carry no tool start here.
	if events := pushPayloads(t,
		`{"type":"response.output_item.added","output_index":3,"item":{"type":"message"}}`,
	); len(events) != 0 {
		t.Fatalf("events = %#v, want none for a message item", events)
	}
}
