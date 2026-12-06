package instance

import (
	"context"
	"reflect"
	"testing"

	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/tools"
)

// noBackend is the test backend that serves nothing; these tests never reach
// an LLM call.
func noBackend(string, string) (provider.Provider, bool) {
	return nil, false
}

func stateless() *Instance {
	return New(models.Catalog{}, noBackend)
}

func toolNames(instance *Instance, caps capabilities.Capabilities) []string {
	definitions := instance.ToolList(caps)
	names := make([]string, len(definitions))
	for index, definition := range definitions {
		names[index] = definition.Name
	}
	return names
}

func echoTool() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name:        "echo",
		Description: "Echoes.",
		Parameters:  tools.SuggestCommand().Parameters,
	}
}

// TestNewDefaultsPorts pins the stateless default ports: zero prompt settings,
// a null recorder and observer that never panic or block, and the standard
// seven bindings.
func TestNewDefaultsPorts(t *testing.T) {
	instance := stateless()
	if got := instance.Prompt(); !reflect.DeepEqual(got, PromptSettings{}) {
		t.Fatalf("Prompt() = %+v, want zero settings", got)
	}
	if len(instance.capabilities) != 7 {
		t.Fatalf("capabilities = %d, want 7 standard bindings", len(instance.capabilities))
	}
	// Null ports are inert: calling them must be safe and side-effect free.
	instance.Recorder().RequestReceived(RequestEvent{})
	instance.Recorder().Outcome(OutcomeEvent{})
	instance.Observer().NoUsageData()
	if instance.Recorder() == nil {
		t.Fatal("Recorder() = nil")
	}
	if instance.Observer() == nil {
		t.Fatal("Observer() = nil")
	}
}

// ---------------------------------------------------------------------
// Stateless defaults
// ---------------------------------------------------------------------

// TestDefaultInstanceHasNoServerTools mirrors
// default_instance_has_no_server_tools_test.
func TestDefaultInstanceHasNoServerTools(t *testing.T) {
	instance := stateless()
	if got, want := toolNames(instance, capabilities.New()), []string{"suggest_command"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList() = %v, want %v", got, want)
	}
	if instance.IsServerTool("web_search") {
		t.Fatal("IsServerTool(web_search) = true, want false")
	}
}

// TestDefaultLimiterAdmitsEveryone mirrors default_limiter_admits_everyone_test.
func TestDefaultLimiterAdmitsEveryone(t *testing.T) {
	instance := stateless()
	target, err := instance.CheckLimit("someone")
	if err != nil {
		t.Fatalf("CheckLimit() error = %v", err)
	}
	want := ChargeTarget{Kind: ChargeTargetUser, ID: "someone"}
	if target != want {
		t.Fatalf("CheckLimit() = %+v, want %+v", target, want)
	}
	if credits := instance.Credits(target); credits != nil {
		t.Fatalf("Credits() = %+v, want nil", credits)
	}
}

// TestDefaultToolResultStoreDeclines mirrors
// default_tool_result_store_declines_test.
func TestDefaultToolResultStoreDeclines(t *testing.T) {
	instance := stateless()
	stored := StoredToolResult{
		UserID:    "someone",
		ToolUseID: "tu_1",
		ToolName:  "web_search",
		Content:   "results",
		IsError:   false,
	}
	// A failed store means the result streams inline to the client.
	if err := instance.StoreToolResult(stored); err == nil {
		t.Fatal("StoreToolResult() error = nil, want a decline")
	}
	if value, ok := instance.FetchToolResult("someone", "tu_1"); ok {
		t.Fatalf("FetchToolResult() = %q, true, want a miss", value)
	}
}

// ---------------------------------------------------------------------
// Capability bindings
// ---------------------------------------------------------------------

func allCapabilities() capabilities.Capabilities {
	return capabilities.FromList([]string{
		"client_v1_read_file",
		"client_v1_edit_file",
		"client_v1_write_file",
		"client_v1_execute_shell_command",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_load_skill",
	})
}

// TestStandardBindingsMatchClientTools mirrors
// standard_bindings_match_client_tools_test.
func TestStandardBindingsMatchClientTools(t *testing.T) {
	all := allCapabilities()
	definitions := stateless().ToolList(all)

	fromBindings := make([]tools.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		if definition.Name == "suggest_command" {
			continue
		}
		fromBindings = append(fromBindings, definition)
	}
	if want := tools.ClientTools(all); !reflect.DeepEqual(fromBindings, want) {
		t.Fatalf("binding tool list = %v, want %v", toolNamesFrom(fromBindings), toolNamesFrom(want))
	}
}

func toolNamesFrom(definitions []tools.ToolDefinition) []string {
	names := make([]string, len(definitions))
	for index, definition := range definitions {
		names[index] = definition.Name
	}
	return names
}

// TestCapabilityGating mirrors capability_gating_test.
func TestCapabilityGating(t *testing.T) {
	caps := capabilities.FromList([]string{"client_v1_read_file"})
	got := toolNames(stateless(), caps)
	want := []string{"suggest_command", "read_file"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList() = %v, want %v", got, want)
	}
}

// TestCapabilityPromptSections mirrors capability_prompt_sections_test.
func TestCapabilityPromptSections(t *testing.T) {
	section := "Reading files: prefer small ranges."
	instance := stateless().WithCapability(CapabilityBinding{
		Capability:    "client_v1_read_file",
		Tool:          tools.ReadFile(),
		PromptSection: &section,
	})

	sections := instance.CapabilityPromptSections(capabilities.FromList([]string{"client_v1_read_file"}))
	if want := []string{section}; !reflect.DeepEqual(sections, want) {
		t.Fatalf("CapabilityPromptSections() = %v, want %v", sections, want)
	}
	if got := instance.CapabilityPromptSections(capabilities.New()); len(got) != 0 {
		t.Fatalf("CapabilityPromptSections(no caps) = %v, want empty", got)
	}
}

// ---------------------------------------------------------------------
// Server tools
// ---------------------------------------------------------------------

// TestServerToolsPrecedeClientTools mirrors server_tools_precede_client_tools_test.
func TestServerToolsPrecedeClientTools(t *testing.T) {
	instance := stateless().WithServerTool(echoTool(), func(context.Context, any) (string, error) {
		return "echoed", nil
	})

	caps := capabilities.FromList([]string{"client_v1_read_file"})
	got := toolNames(instance, caps)
	want := []string{"suggest_command", "echo", "read_file"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList() = %v, want %v", got, want)
	}
	if !instance.IsServerTool("echo") {
		t.Fatal("IsServerTool(echo) = false, want true")
	}
	if instance.IsServerTool("read_file") {
		t.Fatal("IsServerTool(read_file) = true, want false")
	}
}

// TestExecuteServerTool mirrors execute_server_tool_test.
func TestExecuteServerTool(t *testing.T) {
	instance := stateless().WithServerTool(echoTool(), func(context.Context, any) (string, error) {
		return "echoed", nil
	})

	call := turn.ToolCall{ID: "tu_1", Name: "echo", Input: nil}
	result := instance.ExecuteServerTool(context.Background(), call)
	want := turn.ToolResult{ID: "tu_1", Name: "echo", Result: "echoed", IsError: false}
	if result != want {
		t.Fatalf("ExecuteServerTool() = %+v, want %+v", result, want)
	}
}

// TestExecuteServerToolErrorBecomesErrorResult mirrors
// execute_server_tool_error_becomes_error_result_test.
func TestExecuteServerToolErrorBecomesErrorResult(t *testing.T) {
	instance := stateless().WithServerTool(echoTool(), func(context.Context, any) (string, error) {
		return "", errorString("no upstream")
	})

	call := turn.ToolCall{ID: "tu_1", Name: "echo", Input: nil}
	result := instance.ExecuteServerTool(context.Background(), call)
	if !result.IsError {
		t.Fatalf("ExecuteServerTool() = %+v, want an error result", result)
	}
	if result.Result != "no upstream" {
		t.Fatalf("result = %q, want the executor message", result.Result)
	}
}

// TestExecuteUnknownToolIsErrorResult mirrors
// execute_unknown_tool_is_error_result_test.
func TestExecuteUnknownToolIsErrorResult(t *testing.T) {
	call := turn.ToolCall{ID: "tu_1", Name: "mystery", Input: nil}
	result := stateless().ExecuteServerTool(context.Background(), call)
	if !result.IsError {
		t.Fatalf("ExecuteServerTool() = %+v, want an error result", result)
	}
	if result.Result != "Unknown tool: mystery" {
		t.Fatalf("result = %q", result.Result)
	}
}

// errorString is a tiny error literal for tests.
type errorString string

func (e errorString) Error() string { return string(e) }
