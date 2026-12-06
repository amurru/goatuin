package protocol

import (
	"bytes"
	"encoding/json"

	"github.com/amurru/goatuin/internal/protocol/text"
)

const (
	// MaxConversationTokens is the conversation limit: a 200K context with
	// room left for the response.
	MaxConversationTokens = 180_000
	// CharsPerToken is the rough estimation ratio.
	CharsPerToken = 4
)

// TokenEstimate is either an Estimated count or ConversationTooLarge.
type TokenEstimate interface {
	isTokenEstimate()
}

// Estimated is the heuristic token count.
type Estimated int

func (Estimated) isTokenEstimate() {}

// ConversationTooLarge reports that the estimate exceeds MaxConversationTokens.
type ConversationTooLarge struct{}

func (ConversationTooLarge) isTokenEstimate() {}

// EstimateTokens counts message characters (grapheme clusters, not bytes or
// code points) and applies the 4-chars-per-token heuristic. The limit is
// strict: exactly the limit passes.
func EstimateTokens(messages []Message) TokenEstimate {
	totalChars := 0
	for _, message := range messages {
		totalChars += countMessageChars(message)
	}

	estimatedTokens := totalChars / CharsPerToken
	if estimatedTokens > MaxConversationTokens {
		return ConversationTooLarge{}
	}
	return Estimated(estimatedTokens)
}

func countMessageChars(message Message) int {
	switch content := message.Content.(type) {
	case Text:
		return text.GraphemeLen(string(content))
	case Blocks:
		total := 0
		for _, block := range content {
			total += countBlockChars(block)
		}
		return total
	default:
		return 0
	}
}

func countBlockChars(block Block) int {
	switch value := block.(type) {
	case TextBlock:
		return text.GraphemeLen(string(value))
	case ToolUse:
		// The source counts string.length(json.encode(input)), i.e. grapheme
		// clusters of the compact JSON encoding.
		return text.GraphemeLen(string(compactJSON(value.Input)))
	case ToolResult:
		switch body := value.Body.(type) {
		case Inline:
			return text.GraphemeLen(string(body))
		case Remote:
			if body.ContentLength != nil {
				return *body.ContentLength
			}
			return 0
		default:
			return 0
		}
	default:
		return 0
	}
}

// compactJSON re-encodes a tool input the way Gleam's json.encode does:
// compact, no HTML escaping, no trailing newline.
func compactJSON(value any) []byte {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
}
