package instance

import (
	"context"

	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/tools"
)

// ToolExecutor runs one server-side tool. The context bounds the execution
// (client disconnect or turn end); an error becomes an error tool result for
// the model to react to, never a failed turn.
type ToolExecutor func(ctx context.Context, input any) (string, error)

// ServerTool is a tool the server executes mid-turn, as opposed to the client
// tools declared via capabilities.
type ServerTool struct {
	Definition tools.ToolDefinition
	Execute    ToolExecutor
}

// WithServerTool appends a server tool. Registration order is the wire order
// and part of the prompt-cache prefix. It mirrors instance.with_server_tool.
func (i *Instance) WithServerTool(definition tools.ToolDefinition, execute ToolExecutor) *Instance {
	next := *i
	next.serverTools = append(append([]ServerTool(nil), i.serverTools...), ServerTool{
		Definition: definition,
		Execute:    execute,
	})
	return &next
}

// IsServerTool reports whether this server executes a tool with the given
// name. The engine passes this predicate to turn.Classify; nothing below the
// composition root has a compiled-in whitelist.
func (i *Instance) IsServerTool(name string) bool {
	for _, tool := range i.serverTools {
		if tool.Definition.Name == name {
			return true
		}
	}
	return false
}

// ExecuteServerTool runs a registered server tool. Unknown names and executor
// errors both become error tool results for the model to react to, never a
// failed turn. It mirrors instance.execute_server_tool.
func (i *Instance) ExecuteServerTool(ctx context.Context, call turn.ToolCall) turn.ToolResult {
	for _, tool := range i.serverTools {
		if tool.Definition.Name != call.Name {
			continue
		}
		result, err := tool.Execute(ctx, call.Input)
		if err != nil {
			return turn.ToolResult{
				ID:      call.ID,
				Name:    call.Name,
				Result:  err.Error(),
				IsError: true,
			}
		}
		return turn.ToolResult{
			ID:      call.ID,
			Name:    call.Name,
			Result:  result,
			IsError: false,
		}
	}

	return turn.ToolResult{
		ID:      call.ID,
		Name:    call.Name,
		Result:  "Unknown tool: " + call.Name,
		IsError: true,
	}
}

// serverToolDefinitions returns the registered server-tool definitions in
// registration order.
func (i *Instance) serverToolDefinitions() []tools.ToolDefinition {
	definitions := make([]tools.ToolDefinition, len(i.serverTools))
	for index, tool := range i.serverTools {
		definitions[index] = tool.Definition
	}
	return definitions
}
