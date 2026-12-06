package instance

import (
	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/tools"
)

// CapabilityBinding ties a client capability (wire string) to the tool it
// unlocks and, optionally, the system-prompt section that should accompany it.
// Binding order is the tool-list order and therefore part of the prompt-cache
// contract.
type CapabilityBinding struct {
	// Capability is the wire string the client must declare, e.g.
	// "client_v1_read_file".
	Capability string
	// Tool is the enabled tool definition.
	Tool tools.ToolDefinition
	// PromptSection is appended to the system prompt when the capability is
	// enabled. Nil means no section (the standard bindings).
	PromptSection *string
}

// standardBindings returns the standard Atuin CLI client protocol bindings in
// the prompt-cache-stable order tools.StandardBindings established. The
// standard set carries no prompt sections; client_invocations is deliberately
// absent because it gates a protocol feature, not a tool.
func standardBindings() []CapabilityBinding {
	source := tools.StandardBindings()
	bindings := make([]CapabilityBinding, len(source))
	for index, binding := range source {
		bindings[index] = CapabilityBinding{
			Capability: binding.Capability,
			Tool:       binding.Tool,
		}
	}
	return bindings
}

// ToolList assembles the tool list for one turn: suggest_command, then the
// registered server tools in registration order, then the enabled client
// tools in binding order. It mirrors instance.tool_list.
func (i *Instance) ToolList(caps capabilities.Capabilities) []tools.ToolDefinition {
	return tools.ToolList(caps, i.serverToolDefinitions())
}

// CapabilityPromptSections returns the prompt sections contributed by the
// enabled capabilities, in binding order. It mirrors
// instance.capability_prompt_sections.
func (i *Instance) CapabilityPromptSections(caps capabilities.Capabilities) []string {
	var sections []string
	for _, binding := range i.capabilities {
		if !capabilities.Has(caps, binding.Capability) {
			continue
		}
		if binding.PromptSection == nil {
			continue
		}
		sections = append(sections, *binding.PromptSection)
	}
	return sections
}

// WithCapability appends a capability binding after the standard set. It
// mirrors instance.with_capability and is primarily for deployments that serve
// a non-standard client; the standard seven bindings are installed by New.
func (i *Instance) WithCapability(binding CapabilityBinding) *Instance {
	next := *i
	next.capabilities = append(append([]CapabilityBinding(nil), i.capabilities...), binding)
	return &next
}

// WithCapabilities replaces the capability bindings wholesale, for deployments
// that serve a non-standard client. It mirrors instance.with_capabilities.
func (i *Instance) WithCapabilities(bindings []CapabilityBinding) *Instance {
	next := *i
	next.capabilities = append([]CapabilityBinding(nil), bindings...)
	return &next
}
