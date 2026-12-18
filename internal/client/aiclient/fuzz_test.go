package aiclient

import (
	"strings"
	"testing"
)

// FuzzSSEDecoder: arbitrary bytes must never panic the decoder, and it must
// make progress (each call consumes input or returns an error).
func FuzzSSEDecoder(f *testing.F) {
	f.Add("event: text\ndata: {\"content\":\"a\"}\n\n")
	f.Add(": keepalive\n\nevent: done\ndata: {}\n\n")
	f.Add("event: tool_call\ndata: {\"id\":\"x\",\"name\":\"y\",\"input\":[1,2]}\n\n")
	f.Add("event: text\r\ndata: multi\r\ndata: line\r\n\r\n")
	f.Add("event: error\ndata: not json\n\n")

	f.Fuzz(func(t *testing.T, input string) {
		decoder := NewDecoder(strings.NewReader(input))
		frames := 0
		for {
			_, err := decoder.Next()
			if err != nil {
				return
			}
			frames++
			// Every frame needs at least an event line and a blank line in
			// the input, so this bound terminates.
			if frames > len(input)+1 {
				t.Fatalf("decoder produced %d frames from %d bytes", frames, len(input))
			}
		}
	})
}
