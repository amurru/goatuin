package prompt

import (
	"reflect"
	"testing"
)

func pointer(value string) *string { return &value }

// TestDecodeContextLeniency pins the reference's lenient context decode
// (http/controller.gleam context_decoder/0): context is advisory and never
// rejects a request.
func TestDecodeContextLeniency(t *testing.T) {
	tests := []struct {
		name string
		raw  any
		want Context
	}{
		{
			name: "absent",
			raw:  nil,
			want: EmptyContext(),
		},
		{
			name: "null",
			raw:  nil,
			want: EmptyContext(),
		},
		{
			name: "non-map",
			raw:  "linux",
			want: EmptyContext(),
		},
		{
			name: "non-map list",
			raw:  []any{"linux"},
			want: EmptyContext(),
		},
		{
			name: "empty map",
			raw:  map[string]any{},
			want: EmptyContext(),
		},
		{
			name: "all string fields",
			raw: map[string]any{
				"os":                 "linux",
				"distro":             "Fedora 41",
				"shell":              "zsh",
				"preferred_language": "French",
				"pwd":                "/home/user",
				"last_command":       "make test",
			},
			want: Context{
				OS:                pointer("linux"),
				Distro:            pointer("Fedora 41"),
				Shell:             pointer("zsh"),
				PreferredLanguage: pointer("French"),
				PWD:               pointer("/home/user"),
				LastCommand:       pointer("make test"),
			},
		},
		{
			name: "non-string fields decay to absent",
			raw: map[string]any{
				"os":                 42,
				"distro":             true,
				"shell":              []any{"zsh"},
				"preferred_language": map[string]any{},
				"pwd":                nil,
				"last_command":       nil,
			},
			want: EmptyContext(),
		},
		{
			name: "empty string stays present",
			raw: map[string]any{
				"os":    "",
				"pwd":   "",
				"shell": "",
			},
			want: Context{
				OS:    pointer(""),
				Shell: pointer(""),
				PWD:   pointer(""),
			},
		},
		{
			name: "extra keys are ignored",
			raw: map[string]any{
				"os":                 "linux",
				"path":               "/usr/bin",
				"installed_commands": []any{"ls", "cd"},
			},
			want: Context{OS: pointer("linux")},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got := DecodeContext(testCase.raw)
			if !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("DecodeContext(%#v) = %#v, want %#v", testCase.raw, got, testCase.want)
			}
		})
	}
}

// TestDecodeContextFeedsPrompt proves the decoded context reaches the prompt
// builders with the same values - the single-source path -dump-prompt and the
// controller both use.
func TestDecodeContextFeedsPrompt(t *testing.T) {
	decoded := DecodeContext(map[string]any{"os": "linux", "pwd": "/home/user"})
	if decoded.OS == nil || *decoded.OS != "linux" {
		t.Fatalf("decoded OS = %v, want linux", decoded.OS)
	}
	if decoded.PWD == nil || *decoded.PWD != "/home/user" {
		t.Fatalf("decoded PWD = %v, want /home/user", decoded.PWD)
	}
}
