package tools

import "github.com/amurru/goatuin/internal/tools/jsonschema"

// ToolDefinition is one tool advertised to an upstream model: its wire name,
// description, and parameter JSON Schema.
//
// The description and schema are prompt bytes - they sit in the model's cached
// prefix - so changes here invalidate prompt caches and must be deliberate.
// Definitions are transcribed verbatim from atuin-ai-core v0.4.0
// domain/tools.gleam and domain/tools/{web_search,web_scrape}.gleam.
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  jsonschema.Schema
}

// The descriptions below are verbatim prompt bytes. Keep the surrounding
// line breaks: they are part of the cached prefix, and the recorded fixtures
// pin the subset of them that has not drifted since capture.
const (
	suggestCommandDescription = "Suggest a shell command to the user. The command is displayed in the user's terminal\nwhere they can choose to run it. Provide the command with a description, confidence,\nand danger assessment.\n\nOnly call this tool when you have a command to suggest. For pure conversation\n(answers, clarifying questions, explanations), respond with plain text instead.\n"

	readFileDescription = "Reads the contents of a file or directory on the user's system. Use this to\nget context from configuration files, code files, or any relevant text files\nthat can help you understand the user's environment and provide better\nsuggestions, answers, or assistance. Each line is prefixed with its line\nnumber in the file, starting from 1, followed by a `\\t` (tab) character.\n\nDo NOT re-read a file you have already read just to check whether it changed —\nnot even at the start of a new turn. File state is tracked for you: if a file\nchanged after you read it, edit_file fails with an error telling you to read\nit again. Re-read only after that error, or to see content you have not read\nyet (such as a different line range).\n"

	editFileDescription = "Edits a file on the user's system by replacing an exact string match with new\ncontent. The file MUST have been read first using read_file — edits to unread\nfiles will be rejected.\n\nThe old_string must match the file content exactly, including whitespace and\nindentation. By default, old_string must appear exactly once in the file. If\nit appears multiple times and you want to replace all of them, set replace_all\nto true. If it appears multiple times and you only want to replace one, provide\nmore surrounding context in old_string to make the match unique.\n\nUse this for targeted edits to existing files — especially configuration files\nwhere preserving comments, formatting, and key ordering matters. For creating\nnew files, use write_file instead.\n\nIf you get an error saying the file was modified since read, call read_file\nagain to get the current contents before retrying the edit. Do not re-read\nfiles preemptively to guard against this error — attempt the edit first; the\nerror is the signal to re-read.\n"

	writeFileDescription = "Creates a new file or overwrites an existing file on the user's system.\nUse this to write complete file contents when creating new files or when\nthe entire content needs to be replaced.\n\nFor new files: just provide file_path and content. Parent directories will\nbe created automatically.\n\nFor existing files: you MUST set overwrite to true. If the file exists and\noverwrite is not set, an error will be returned. Consider using edit_file\ninstead if you only need to change a small part of an existing file — it\npreserves formatting and is safer for config files.\n"

	atuinHistoryDescription = "Searches the user's Atuin command history for relevant past commands.\nUse this when multiple commands might be relevant and you want to know what\ntools the user uses most, or when the user references a previously run\ncommand that you don't have the details for.\n\nThere are multiple filter modes to choose from; opt for the least intrusive\nunless there's a good reason to use a more general mode:\n* workspace - only search commands from the current git project\n  E.g. \"when did the tests last pass?\" -> the user is probably referring to recent test commands in this project\n* directory - only search commands run from the current directory\n  Usually similar to workspace but without git context; can be useful if the user is asking about\n  commands they've run in this part of the filesystem, but workspace is usually more appropriate\n* session - only search commands from the current shell session\n  E.g. \"why did that command fail?\" -> the user is probably referring to the most recent command in that session\n* host - search all commands from the current machine, regardless of session or directory\n  E.g. \"when did I last restart postgresql?\" -> the user is probably referring to any command they've run to restart\n  postgresql on this machine, not just in this project or session\n* global - search all commands from all machines\n  E.g. \"what's the most common way I use docker?\" -> the user is probably referring to their overall docker usage,\n  not just in this project or session\n"

	atuinOutputDescription = "Looks up the full output of a command from the user's Atuin history. Use this to read the\ncaptured stdout/stderr for a specific history entry. Pass a history entry's ID as `history_id` to retrieve\nthe output. History IDs come from `atuin_history` results (the `id` field) or from the `last_command` value\nin the turn_context block — when the user refers to their most recent command (\"fix that\", \"why did that\nfail\"), pass the last_command's History ID directly instead of searching history first.\n\nUse `ranges` to request specific line ranges from the output. Each range is a `[start, end]` pair\nwhere both indices are 0-based and inclusive. Negative indices count from the end: `-1` is the last\nline, `-200` is the 200th-from-last.\n\nCommon patterns:\n* First look: `[[0, 100], [-200, -1]]` — head and tail in one call\n* Entire output: `[[0, -1]]` — use sparingly and only when total length is already known or expected to be small\n* Drill into middle: `[[250, 275]]`\n* Combination: `[[0, 50], [250, 275], [-100, -1]]`\n\nThe returned output has line numbers prefixed (starting from 1) followed by a tab character, just like `read_file`,\nto help you correlate it with the original command output and refer back to specific lines in your response.\n"

	executeShellCommandDescription = "Executes a shell command on the user's system and returns the output. Use this\nto run commands that can provide information or context that helps you answer\nthe user's question or fulfill their request. Be cautious with this tool, as\nit can have side effects on the user's system. Always prefer read-only commands\nand avoid destructive actions unless absolutely necessary and you have high\nconfidence it's what the user wants.\n\nDo not use this tool when another tool - like read_file or edit_file - would be\nmore appropriate, unless you have a good reason to do so.\n\nIMPORTANT: do *NOT* use this tool if simply suggesting a command for the user\nto run themselves would suffice. This tool should only be used when you need\nto get information from the user's system that you can't get through other\ntools, and that is necessary to answer the user's question or fulfill their\nrequest OR the user has a preference for you to run commands directly:\n\n- \"How do I find the largest file in this directory\" -> Suggest a command instead\n- \"What is the largest file in this directory\" -> Answer the question using a tool call\n"

	loadSkillDescription = "Loads the full content of a skill by name. Skills are user-defined instruction\nsets (playbooks, conventions, workflows) that the user has configured on their\nsystem. The available skills and their descriptions are listed in the system\nprompt. Use this tool when a skill's instructions are relevant to the current\ntask. The tool returns the skill's full body content with any embedded shell\ncommands already executed and substituted.\n"
)

// SuggestCommand returns the structured command-output tool. It is always
// registered first and is never capability-gated: every client gets it.
func SuggestCommand() ToolDefinition {
	return ToolDefinition{
		Name:        "suggest_command",
		Description: suggestCommandDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"command",
				jsonschema.String().Description("The shell command to suggest to the user"),
			),
			jsonschema.Prop(
				"description",
				jsonschema.String().Description("Brief description of the command"),
			),
			jsonschema.Prop(
				"confidence",
				jsonschema.String().
					EnumStrings("high", "med", "low").
					Description("Confidence level in the suggested command"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"confidence_notes",
				jsonschema.String().Description("Brief explanation of confidence level"),
			)),
			jsonschema.Prop(
				"danger",
				jsonschema.String().
					EnumStrings("high", "med", "low").
					Description("Safety level: high = destructive/sudo, med = modifies files, low = safe read-only"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"danger_notes",
				jsonschema.String().
					Description("Brief explanation of safety concerns (e.g., 'deletes files recursively')"),
			)),
		),
	}
}

// ReadFile returns the read_file client tool.
func ReadFile() ToolDefinition {
	return ToolDefinition{
		Name:        "read_file",
		Description: readFileDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"file_path",
				jsonschema.String().
					Description("The path to the file or directory to read, relative to the current directory or absolute"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"limit",
				jsonschema.Integer().
					MinimumInt(1).
					MaximumInt(1000).
					Description("Maximum number of lines to read from the file (default: 100, max 1000). Ignored if reading a directory."),
			)),
			jsonschema.Optional(jsonschema.Prop(
				"offset",
				jsonschema.Integer().
					Description("Number of lines to skip from the start of the file before reading (default: 0). Ignored if reading a directory."),
			)),
		),
	}
}

// EditFile returns the edit_file client tool.
func EditFile() ToolDefinition {
	return ToolDefinition{
		Name:        "edit_file",
		Description: editFileDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"file_path",
				jsonschema.String().
					Description("The path to the file to edit, relative to the current directory or absolute"),
			),
			jsonschema.Prop(
				"old_string",
				jsonschema.String().
					Description("The exact text to find in the file. Must match byte-for-byte including whitespace and indentation."),
			),
			jsonschema.Prop(
				"new_string",
				jsonschema.String().Description("The text to replace old_string with"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"replace_all",
				jsonschema.Boolean().
					Description("If true, replace all occurrences of old_string. If false (default), old_string must appear exactly once."),
			)),
		),
	}
}

// WriteFile returns the write_file client tool.
func WriteFile() ToolDefinition {
	return ToolDefinition{
		Name:        "write_file",
		Description: writeFileDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"file_path",
				jsonschema.String().
					Description("The path to the file to write, relative to the current directory or absolute"),
			),
			jsonschema.Prop(
				"content",
				jsonschema.String().Description("The complete content to write to the file"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"overwrite",
				jsonschema.Boolean().
					Description("Must be set to true to overwrite an existing file. If false (default), writing to an existing file will return an error."),
			)),
		),
	}
}

// AtuinHistory returns the atuin_history client tool.
func AtuinHistory() ToolDefinition {
	return ToolDefinition{
		Name:        "atuin_history",
		Description: atuinHistoryDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"query",
				jsonschema.String().
					Description("Search query to find relevant commands in history; use empty string to return most recent commands"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"limit",
				jsonschema.Integer().
					MinimumInt(1).
					MaximumInt(50).
					Description("Maximum number of results to return (default: 10)"),
			)),
			jsonschema.Prop(
				"filter_modes",
				jsonschema.Array(
					jsonschema.String().
						EnumStrings("workspace", "directory", "session", "host", "global"),
				).Description("A list of filter modes, in order of priority. The first allowed mode will be returned."),
			),
		),
	}
}

// AtuinOutput returns the atuin_output client tool.
func AtuinOutput() ToolDefinition {
	return ToolDefinition{
		Name:        "atuin_output",
		Description: atuinOutputDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"history_id",
				jsonschema.String().
					Description("The history entry ID returned by the atuin_history tool"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"ranges",
				jsonschema.Array(
					jsonschema.Array(jsonschema.Integer()).
						MinItems(2).
						MaxItems(2),
				).
					MaxItems(10).
					Description("Array of [start, end] line ranges (0-based, inclusive, negative = from end). Default: [[0, 1000]]. Max 10 ranges per call."),
			)),
		),
	}
}

// ExecuteShellCommand returns the execute_shell_command client tool.
func ExecuteShellCommand() ToolDefinition {
	return ToolDefinition{
		Name:        "execute_shell_command",
		Description: executeShellCommandDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"command",
				jsonschema.String().
					Description("The shell command to execute. Use this to get information from the user's system that can help you answer their question or fulfill their request. Be cautious and prefer read-only commands when possible."),
			),
			jsonschema.Prop(
				"shell",
				jsonschema.String().
					EnumStrings("bash", "fish", "zsh", "nu").
					Description("Which shell to use for execution"),
			),
			jsonschema.Optional(jsonschema.Prop(
				"timeout",
				jsonschema.Integer().
					MinimumInt(1).
					MaximumInt(600).
					Description("Maximum time in seconds to allow the command to run before cancelling it (default: 30, max: 600)"),
			)),
			jsonschema.Prop(
				"description",
				jsonschema.String().
					Description("Brief description of why you need to run this command or what information you're trying to get from it"),
			),
		),
	}
}

// LoadSkill returns the load_skill client tool.
func LoadSkill() ToolDefinition {
	return ToolDefinition{
		Name:        "load_skill",
		Description: loadSkillDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"name",
				jsonschema.String().
					Description("The name of the skill to load, as listed in the available skills"),
			),
		),
	}
}
