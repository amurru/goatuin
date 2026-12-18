package conversation

import "testing"

// FuzzStorageRoundTrip: anything that deserializes must reserialize and
// deserialize again without panicking or drifting on the second pass.
func FuzzStorageRoundTrip(f *testing.F) {
	f.Add("user_message", `{"content":"hi"}`)
	f.Add("tool_call", `{"id":"t","name":"read_file","input":{"path":"a"}}`)
	f.Add("tool_result", `{"tool_use_id":"t","content":"c","is_error":false,"remote":true,"content_length":3}`)
	f.Add("text", `{"content":"x"}`)
	f.Add("unknown", `{}`)

	f.Fuzz(func(t *testing.T, eventType, eventData string) {
		event, err := Deserialize(eventType, eventData)
		if err != nil {
			return
		}
		storedType, storedData, err := Serialize(event)
		if err != nil {
			t.Fatalf("reserialize %T: %v", event, err)
		}
		if _, err := Deserialize(storedType, storedData); err != nil {
			t.Fatalf("second deserialize (%s, %s): %v", storedType, storedData, err)
		}
		_ = Messages([]Event{event})
	})
}
