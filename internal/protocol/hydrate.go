package protocol

// ToolResultUnavailable is the placeholder used when a remote tool result can
// no longer be found.
const ToolResultUnavailable = "[Tool result no longer available]"

// ToolResultLookup resolves a remote tool result by its tool_use_id. The
// second return value reports whether the result was found.
type ToolResultLookup func(toolUseID string) (string, bool)

// Hydrate resolves remote tool-result bodies to inline content through lookup.
// A missing result degrades to ToolResultUnavailable rather than failing the
// request. Non-remote blocks are untouched.
func Hydrate(messages []Message, lookup ToolResultLookup) []Message {
	hydrated := make([]Message, len(messages))
	for index, message := range messages {
		blocks, ok := message.Content.(Blocks)
		if !ok {
			hydrated[index] = message
			continue
		}

		resolved := make(Blocks, len(blocks))
		for blockIndex, block := range blocks {
			resolved[blockIndex] = hydrateBlock(block, lookup)
		}
		hydrated[index] = Message{Role: message.Role, Content: resolved}
	}
	return hydrated
}

func hydrateBlock(block Block, lookup ToolResultLookup) Block {
	result, ok := block.(ToolResult)
	if !ok {
		return block
	}
	if _, remote := result.Body.(Remote); !remote {
		return block
	}

	content, found := lookup(result.ToolUseID)
	if !found {
		content = ToolResultUnavailable
	}
	return ToolResult{
		ToolUseID: result.ToolUseID,
		Body:      Inline(content),
		IsError:   result.IsError,
	}
}
