// Package openaicompat ports the OpenAI-compatible chat-completions message
// projection from atuin-ai-core's llm/openai_compat.gleam: assembly, cache
// points, history normalization, and the wire encoding of messages.
package openaicompat

import (
	"strings"

	"github.com/amurru/goatuin/internal/protocol"
)

// CacheControl marks whether a content part carries a prompt-cache
// breakpoint. It mirrors the Gleam CacheControl union.
type CacheControl uint8

const (
	// NoCache leaves the part out of the cached prefix.
	NoCache CacheControl = iota
	// Ephemeral places a cache_control breakpoint on the part.
	Ephemeral
)

// ContentPart is one text part of a message's content array.
type ContentPart struct {
	Text         string
	CacheControl CacheControl
}

// ToolCall is one assistant tool call in the OpenAI wire form. ArgumentsJSON
// is the compact JSON encoding of the original tool input.
type ToolCall struct {
	ID            string
	Name          string
	ArgumentsJSON string
}

// Message is one projected wire message: SystemMessage, UserMessage,
// AssistantMessage, or ToolMessage.
type Message interface {
	isMessage()
}

// SystemMessage is the leading system prompt message.
type SystemMessage struct {
	Content []ContentPart
}

func (SystemMessage) isMessage() {}

// UserMessage is a user or turn-context message.
type UserMessage struct {
	Content []ContentPart
}

func (UserMessage) isMessage() {}

// AssistantMessage is an assistant turn. A nil Content encodes as JSON null
// (tool calls only); a non-nil Content is the text-part array.
type AssistantMessage struct {
	Content   *[]ContentPart
	ToolCalls []ToolCall
}

func (AssistantMessage) isMessage() {}

// ToolMessage is one tool result, addressed by the relayed tool-call ID.
type ToolMessage struct {
	ToolCallID string
	Content    string
}

func (ToolMessage) isMessage() {}

// Assemble builds the full message list for one LLM call: the system prompt
// first, then the conversation history, then the volatile turn-context block
// as a trailing user message.
//
// Cache points index units of this assembly: the system prompt is unit 0, each
// history message is one unit (even when it projects to several wire messages,
// e.g. tool results), and the turn context is the last. Negative indices count
// back from the end of the unit list.
func Assemble(system *string, messages []protocol.Message, turnContext *string, cachePoints []int) []Message {
	normalized := normalizeHistory(messages)

	unitCount := len(normalized)
	if system != nil {
		unitCount++
	}
	if turnContext != nil {
		unitCount++
	}

	projected := make([]Message, 0, len(normalized)+2)
	unit := 0

	if system != nil {
		cache := cacheControl(checkCachePoint(unit, unitCount, cachePoints))
		projected = append(projected, SystemMessage{Content: []ContentPart{{Text: *system, CacheControl: cache}}})
		unit++
	}

	for _, message := range normalized {
		cache := cacheControl(checkCachePoint(unit, unitCount, cachePoints))
		projected = append(projected, fromRequestMessage(message, cache)...)
		unit++
	}

	if turnContext != nil {
		cache := cacheControl(checkCachePoint(unit, unitCount, cachePoints))
		projected = append(projected, UserMessage{
			Content: []ContentPart{{Text: *turnContext, CacheControl: cache}},
		})
	}

	return projected
}

// AssembleLeadingContext assembles with the volatile turn-context block as the
// FIRST user message and no cache breakpoints: the layout for providers whose
// prompt caching is automatic prefix matching. It mirrors the
// openai_endpoint layout.
func AssembleLeadingContext(system *string, messages []protocol.Message, turnContext *string) []Message {
	if turnContext != nil {
		leading := make([]protocol.Message, 0, len(messages)+1)
		leading = append(leading, protocol.Message{Role: protocol.RoleUser, Content: protocol.Text(*turnContext)})
		leading = append(leading, messages...)
		messages = leading
	}

	return Assemble(system, messages, nil, nil)
}

func checkCachePoint(index, unitCount int, cachePoints []int) bool {
	for _, point := range cachePoints {
		if point >= 0 {
			if point == index {
				return true
			}
			continue
		}
		if point+unitCount == index {
			return true
		}
	}
	return false
}

func cacheControl(shouldCache bool) CacheControl {
	if shouldCache {
		return Ephemeral
	}
	return NoCache
}

// normalizeHistory applies the provider-compat fixups before encoding:
// blank assistant turns are dropped, and an unanswered suggest_command
// followed directly by a plain user message gets a constant acknowledgement
// tool result injected between them.
func normalizeHistory(messages []protocol.Message) []protocol.Message {
	filtered := make([]protocol.Message, 0, len(messages))
	for _, message := range messages {
		if !blankAssistantMessage(message) {
			filtered = append(filtered, message)
		}
	}
	return injectSuggestCommandAcks(filtered)
}

func blankAssistantMessage(message protocol.Message) bool {
	if message.Role != protocol.RoleAssistant {
		return false
	}

	switch content := message.Content.(type) {
	case protocol.Text:
		return strings.TrimSpace(string(content)) == ""
	case protocol.Blocks:
		for _, block := range content {
			if text, ok := block.(protocol.TextBlock); ok {
				if strings.TrimSpace(string(text)) != "" {
					return false
				}
				continue
			}
			return false
		}
		return true
	default:
		return false
	}
}

func injectSuggestCommandAcks(messages []protocol.Message) []protocol.Message {
	if len(messages) < 2 {
		return messages
	}

	assistant := messages[0]
	next := messages[1]
	rest := messages[2:]

	if id, ok := unansweredSuggestCommand(assistant, next); ok {
		result := make([]protocol.Message, 0, len(messages)+1)
		result = append(result, assistant, suggestCommandAck(id))
		result = append(result, injectSuggestCommandAcks(append([]protocol.Message{next}, rest...))...)
		return result
	}

	result := make([]protocol.Message, 0, len(messages))
	result = append(result, assistant)
	result = append(result, injectSuggestCommandAcks(append([]protocol.Message{next}, rest...))...)
	return result
}

func unansweredSuggestCommand(message, next protocol.Message) (string, bool) {
	if message.Role != protocol.RoleAssistant || next.Role != protocol.RoleUser {
		return "", false
	}

	blocks, ok := message.Content.(protocol.Blocks)
	if !ok {
		return "", false
	}
	if _, ok := next.Content.(protocol.Text); !ok {
		return "", false
	}

	for _, block := range blocks {
		toolUse, ok := block.(protocol.ToolUse)
		if ok && toolUse.Name == "suggest_command" {
			return toolUse.ID, true
		}
	}
	return "", false
}

func suggestCommandAck(toolUseID string) protocol.Message {
	return protocol.Message{
		Role: protocol.RoleUser,
		Content: protocol.Blocks([]protocol.Block{
			protocol.ToolResult{
				ToolUseID: toolUseID,
				Body:      protocol.Inline(`{"success": true}`),
				IsError:   false,
			},
		}),
	}
}

func fromRequestMessage(message protocol.Message, shouldCache CacheControl) []Message {
	switch message.Role {
	case protocol.RoleUser:
		switch content := message.Content.(type) {
		case protocol.Text:
			return []Message{UserMessage{Content: []ContentPart{{Text: string(content), CacheControl: shouldCache}}}}
		case protocol.Blocks:
			return userMessagesFromBlocks(content, shouldCache)
		}
	case protocol.RoleAssistant:
		switch content := message.Content.(type) {
		case protocol.Text:
			parts := []ContentPart{{Text: string(content), CacheControl: shouldCache}}
			return []Message{AssistantMessage{Content: optionalContent(parts), ToolCalls: []ToolCall{}}}
		case protocol.Blocks:
			// Blank text blocks would encode as empty text parts, which
			// providers reject even alongside tool calls.
			filtered := make(protocol.Blocks, 0, len(content))
			for _, block := range content {
				if text, ok := block.(protocol.TextBlock); ok && strings.TrimSpace(string(text)) == "" {
					continue
				}
				filtered = append(filtered, block)
			}

			parts := contentPartsFromBlocks(filtered, shouldCache)
			toolCalls := toolCallsFromBlocks(filtered)
			if len(parts) == 0 && len(toolCalls) == 0 {
				return nil
			}
			return []Message{AssistantMessage{Content: optionalContent(parts), ToolCalls: toolCalls}}
		}
	}
	return nil
}

func contentPartsFromBlocks(blocks protocol.Blocks, shouldCache CacheControl) []ContentPart {
	parts := make([]ContentPart, 0, len(blocks))
	textCount := countTextBlocks(blocks)
	textIndex := 0

	for _, block := range blocks {
		text, ok := block.(protocol.TextBlock)
		if !ok {
			continue
		}
		cache := NoCache
		if shouldCache == Ephemeral && textIndex == textCount-1 {
			cache = Ephemeral
		}
		parts = append(parts, ContentPart{Text: string(text), CacheControl: cache})
		textIndex++
	}
	return parts
}

func countTextBlocks(blocks protocol.Blocks) int {
	count := 0
	for _, block := range blocks {
		if _, ok := block.(protocol.TextBlock); ok {
			count++
		}
	}
	return count
}

func toolCallsFromBlocks(blocks protocol.Blocks) []ToolCall {
	calls := make([]ToolCall, 0, len(blocks))
	for _, block := range blocks {
		toolUse, ok := block.(protocol.ToolUse)
		if !ok {
			continue
		}
		calls = append(calls, ToolCall{
			ID:            toolUse.ID,
			Name:          toolUse.Name,
			ArgumentsJSON: encodeToolInput(toolUse.Input),
		})
	}
	return calls
}

func userMessagesFromBlocks(blocks protocol.Blocks, shouldCache CacheControl) []Message {
	messages := make([]Message, 0, len(blocks))
	pending := make([]ContentPart, 0, len(blocks))
	textCount := countTextBlocks(blocks)
	textIndex := 0

	flush := func() {
		if len(pending) == 0 {
			return
		}
		// pending is appended in encounter order (the Gleam prepends then
		// reverses both the parts and the message list); copy it as-is.
		parts := make([]ContentPart, len(pending))
		copy(parts, pending)
		messages = append(messages, UserMessage{Content: parts})
		pending = pending[:0]
	}

	for _, block := range blocks {
		switch value := block.(type) {
		case protocol.TextBlock:
			cache := NoCache
			if shouldCache == Ephemeral && textIndex == textCount-1 {
				cache = Ephemeral
			}
			pending = append(pending, ContentPart{Text: string(value), CacheControl: cache})
			textIndex++
		case protocol.ToolResult:
			flush()
			messages = append(messages, ToolMessage{
				ToolCallID: value.ToolUseID,
				Content:    toolResultBodyToString(value.Body),
			})
		}
	}
	flush()
	return messages
}

func toolResultBodyToString(body protocol.ToolResultBody) string {
	switch value := body.(type) {
	case protocol.Inline:
		return string(value)
	case protocol.Remote:
		return "TODO: fetch remote content"
	default:
		return "TODO: fetch remote content"
	}
}

func optionalContent(parts []ContentPart) *[]ContentPart {
	if len(parts) == 0 {
		return nil
	}
	return &parts
}
