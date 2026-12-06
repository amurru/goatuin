package tools

import "github.com/amurru/goatuin/internal/domain/capabilities"

// CapabilityBinding ties a client capability wire string to the tool definition
// it unlocks. The order of bindings is the tool-list order and therefore part
// of the prompt-cache contract.
type CapabilityBinding struct {
	Capability string
	Tool       ToolDefinition
}

// StandardBindings returns the standard Atuin CLI client protocol bindings in
// the prompt-cache-stable order established by ClientTools. client_invocations
// is deliberately absent: it gates a protocol feature (invocation IDs), not a
// tool.
//
// Mirrors instance.standard_bindings in atuin-ai-core v0.4.0.
func StandardBindings() []CapabilityBinding {
	return []CapabilityBinding{
		{Capability: "client_v1_read_file", Tool: ReadFile()},
		{Capability: "client_v1_edit_file", Tool: EditFile()},
		{Capability: "client_v1_write_file", Tool: WriteFile()},
		{Capability: "client_v1_atuin_history", Tool: AtuinHistory()},
		{Capability: "client_v1_atuin_output", Tool: AtuinOutput()},
		{Capability: "client_v1_execute_shell_command", Tool: ExecuteShellCommand()},
		{Capability: "client_v1_load_skill", Tool: LoadSkill()},
	}
}

// ClientTools returns the client-side tool definitions enabled by caps, in the
// stable order the prompt cache depends on. This mirrors tools.client_tools:
// the gating is compiled into the package rather than registration-driven.
func ClientTools(caps capabilities.Capabilities) []ToolDefinition {
	definitions := make([]ToolDefinition, 0, 7)
	if caps.ReadFile {
		definitions = append(definitions, ReadFile())
	}
	if caps.EditFile {
		definitions = append(definitions, EditFile())
	}
	if caps.WriteFile {
		definitions = append(definitions, WriteFile())
	}
	if caps.AtuinHistory {
		definitions = append(definitions, AtuinHistory())
	}
	if caps.AtuinOutput {
		definitions = append(definitions, AtuinOutput())
	}
	if caps.ExecuteShellCommand {
		definitions = append(definitions, ExecuteShellCommand())
	}
	if caps.LoadSkill {
		definitions = append(definitions, LoadSkill())
	}
	return definitions
}

// EnabledTools filters bindings by the declared capabilities, preserving
// binding order.
func EnabledTools(caps capabilities.Capabilities, bindings []CapabilityBinding) []ToolDefinition {
	definitions := make([]ToolDefinition, 0, len(bindings))
	for _, binding := range bindings {
		if capabilities.Has(caps, binding.Capability) {
			definitions = append(definitions, binding.Tool)
		}
	}
	return definitions
}

// ToolList assembles the tool list for one turn: suggest_command first, then
// the registered server tools in registration order, then the enabled client
// tools in binding order.
//
// The list is a pure function of the capabilities and the server-tool
// registrations: repeated calls with the same inputs return the same bytes.
// Mirrors instance.tool_list in atuin-ai-core v0.4.0.
func ToolList(caps capabilities.Capabilities, serverTools []ToolDefinition) []ToolDefinition {
	definitions := make([]ToolDefinition, 0, 1+len(serverTools)+len(StandardBindings()))
	definitions = append(definitions, SuggestCommand())
	definitions = append(definitions, serverTools...)
	definitions = append(definitions, EnabledTools(caps, StandardBindings())...)
	return definitions
}
