package conversation

import "encoding/json"

// API message shapes. Structs (not maps) pin key order to upstream's
// serde_json map insertion order: role then content, and within a content
// block type then its fields.

type apiMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolUseBlock struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// toolResultBlock covers both shapes upstream builds:
//   - inline: type, tool_use_id, content, is_error
//   - remote: type, tool_use_id, remote, is_error, [content_length]
//
// content is omitted for remote results, remote is omitted for inline ones.
type toolResultBlock struct {
	Type          string `json:"type"`
	ToolUseID     string `json:"tool_use_id"`
	Content       string `json:"content,omitempty"`
	Remote        bool   `json:"remote,omitempty"`
	IsError       bool   `json:"is_error"`
	ContentLength *int   `json:"content_length,omitempty"`
}

// Messages projects events to the chat API message list. It is the canonical
// conversion, also used per turn by the context window builder.
//
// Adjacent Text and ToolCall events combine into one assistant message with
// mixed content blocks; tool results become user messages; out-of-band output
// is dropped.
func Messages(events []Event) []any {
	messages := make([]any, 0, len(events))
	for i := 0; i < len(events); {
		switch event := events[i].(type) {
		case UserMessage:
			messages = append(messages, apiMessage{Role: "user", Content: event.Content})
			i++
		case Text:
			if event.Content == "" {
				i++
				continue
			}
			if _, nextIsToolCall := eventAt(events, i+1).(ToolCall); nextIsToolCall {
				blocks := []any{}
				if event.Content != "" {
					blocks = append(blocks, textBlock{Type: "text", Text: event.Content})
				}
				for {
					call, ok := eventAt(events, i+1).(ToolCall)
					if !ok {
						break
					}
					blocks = append(blocks, toolUseBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: call.Input})
					i++
				}
				messages = append(messages, apiMessage{Role: "assistant", Content: blocks})
			} else {
				messages = append(messages, apiMessage{Role: "assistant", Content: event.Content})
			}
			i++
		case ToolCall:
			blocks := []any{}
			for i < len(events) {
				call, ok := events[i].(ToolCall)
				if !ok {
					break
				}
				blocks = append(blocks, toolUseBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: call.Input})
				i++
			}
			messages = append(messages, apiMessage{Role: "assistant", Content: blocks})
		case ToolResult:
			block := toolResultBlock{
				Type:          "tool_result",
				ToolUseID:     event.ToolUseID,
				Content:       event.Content,
				IsError:       event.IsError,
				ContentLength: event.ContentLength,
			}
			if event.Remote {
				block.Remote = true
				block.Content = ""
			}
			messages = append(messages, apiMessage{Role: "user", Content: []any{block}})
			i++
		case OutOfBandOutput:
			i++
		case SystemContext:
			messages = append(messages, apiMessage{Role: "user", Content: event.Content})
			i++
		case SkillInvocation:
			header := "[Loaded skill: " + event.Name + "]"
			if event.Arguments != nil {
				header = "[Loaded skill: " + event.Name + "]\n[Arguments: " + *event.Arguments + "]"
			}
			messages = append(messages, apiMessage{Role: "user", Content: header + "\n\n" + event.Content})
			i++
		default:
			i++
		}
	}
	return messages
}

func eventAt(events []Event, index int) Event {
	if index < 0 || index >= len(events) {
		return nil
	}
	return events[index]
}
