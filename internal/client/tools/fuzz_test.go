package tools

import "testing"

// FuzzRegistryParse: arbitrary tool names and argument bytes must never panic
// a parser.
func FuzzRegistryParse(f *testing.F) {
	f.Add("read_file", []byte(`{"file_path":"/tmp/a","offset":1,"limit":2}`))
	f.Add("edit_file", []byte(`{"file_path":"/tmp/a","old_string":"a","new_string":"b"}`))
	f.Add("write_file", []byte(`{"file_path":"/tmp/a","content":"x"}`))
	f.Add("execute_shell_command", []byte(`{"command":"ls","timeout":1}`))
	f.Add("atuin_history", []byte(`{"query":"x","filter_modes":["host"]}`))
	f.Add("load_skill", []byte(`{"name":"x"}`))
	f.Add("unknown", []byte(`null`))

	f.Fuzz(func(t *testing.T, name string, input []byte) {
		_, _ = Registry{}.Parse(name, input)
	})
}

// FuzzGlobMatch: scope globbing must never panic.
func FuzzGlobMatch(f *testing.F) {
	f.Add("*.md", "notes.md")
	f.Add("**/*.rs", "crates/a/b.rs")
	f.Add("[!a]", "b")

	f.Fuzz(func(t *testing.T, pattern, name string) {
		_ = globMatch(pattern, name)
	})
}
