package tui

// Rendering of conversation events for the live tail and scrollback.

import (
	"encoding/json"
	"strings"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/ellipsis"
)

// renderEvents renders a slice of the conversation log as plain lines.
func renderEvents(events []conversation.Event) []string {
	var lines []string
	for _, event := range events {
		lines = append(lines, renderEvent(event)...)
	}
	return lines
}

// renderEventLines is renderEvents for a slice.
func renderEventLines(events []conversation.Event) []string { return renderEvents(events) }

func renderEvent(event conversation.Event) []string {
	switch typed := event.(type) {
	case conversation.UserMessage:
		content := strings.TrimRight(typed.Content, " \t\n")
		var lines []string
		for _, line := range strings.Split(content, "\n") {
			lines = append(lines, userStyle.Render("> "+line))
		}
		return lines
	case conversation.Text:
		return strings.Split(strings.TrimRight(typed.Content, " \t\n"), "\n")
	case conversation.ToolCall:
		return describeToolCall(typed.Name, typed.Input)
	case conversation.ToolResult:
		if typed.IsError {
			return []string{errorStyle.Render("  ⎿ error: " + clip(firstLine(typed.Content), 200))}
		}
		return []string{dimStyle.Render("  ⎿ " + clip(firstLine(typed.Content), 200))}
	case conversation.SystemContext:
		return []string{dimStyle.Render("[" + typed.Content + "]")}
	case conversation.SkillInvocation:
		invocation := "/" + typed.Name
		if typed.Arguments != nil {
			invocation += " " + *typed.Arguments
		}
		return []string{dimStyle.Render(invocation)}
	case conversation.OutOfBandOutput:
		if typed.Content == "" {
			return nil
		}
		return []string{dimStyle.Render(typed.Content)}
	default:
		return nil
	}
}

// describeToolCall renders one tool invocation with its most useful fields.
func describeToolCall(name string, input json.RawMessage) []string {
	var fields map[string]any
	_ = json.Unmarshal(input, &fields)
	field := func(key string) string {
		if value, ok := fields[key].(string); ok {
			return value
		}
		return ""
	}

	header := toolStyle.Render("⏺ " + name)
	switch name {
	case "suggest_command":
		command := field("command")
		lines := []string{header, "  " + userStyle.Render(command)}
		if description := field("description"); description != "" {
			lines = append(lines, dimStyle.Render("  "+description))
		}
		if danger := field("danger"); danger != "" && danger != "low" {
			notes := field("danger_notes")
			line := "  ⚠ danger: " + danger
			if notes != "" {
				line += " - " + notes
			}
			lines = append(lines, errorStyle.Render(line))
		}
		return lines
	case "read_file", "edit_file", "write_file":
		path := field("file_path")
		return []string{header + "(" + path + ")"}
	case "execute_shell_command":
		command := field("command")
		return []string{header, dimStyle.Render("  $ " + command)}
	case "atuin_history":
		return []string{header + "(" + field("query") + ")"}
	case "load_skill":
		return []string{header + "(" + field("name") + ")"}
	case "web_search":
		return []string{header + "(" + field("query") + ")"}
	case "web_scrape":
		return []string{header + "(" + field("url") + ")"}
	default:
		return []string{header}
	}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func clip(text string, max int) string {
	return ellipsis.Ellipsize(text, ellipsis.Bytes(max), ellipsis.End, "...")
}
