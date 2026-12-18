package aiclient

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestSaveModelSelection(t *testing.T) {
	cases := map[string]struct {
		existing *string
	}{
		"new file":         {nil},
		"replaces the old": {strPtr(`model = "old"` + "\n")},
		"keeps the rest":   {strPtr("# my server\nendpoint = \"http://localhost:8080\"\n\n[opening]\nsend_cwd = true\n")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ai.toml")
			if tc.existing != nil {
				if err := os.WriteFile(path, []byte(*tc.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if err := SaveModelSelection(path, "llama"); err != nil {
				t.Fatal(err)
			}

			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := toml.Unmarshal(saved, &document); err != nil {
				t.Fatalf("saved file does not parse: %v\n%s", err, saved)
			}
			if document["model"] != "llama" {
				t.Fatalf("model = %v\n%s", document["model"], saved)
			}

			existing := ""
			if tc.existing != nil {
				existing = *tc.existing
			}
			for _, line := range strings.Split(existing, "\n") {
				if line == "" || strings.HasPrefix(strings.TrimSpace(line), "model") {
					continue
				}
				if !hasLine(string(saved), line) {
					t.Errorf("lost %q:\n%s", line, saved)
				}
			}
		})
	}
}

func TestSaveModelSelectionDoesNotTouchTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ai.toml")
	original := "[capabilities]\nmodel = \"not-the-root-key\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveModelSelection(path, "llama"); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(path)
	var document map[string]any
	if err := toml.Unmarshal(saved, &document); err != nil {
		t.Fatal(err)
	}
	capabilities := document["capabilities"].(map[string]any)
	if capabilities["model"] != "not-the-root-key" {
		t.Fatalf("table key changed: %s", saved)
	}
	if document["model"] != "llama" {
		t.Fatalf("root model missing: %s", saved)
	}
}

func hasLine(haystack, needle string) bool {
	for _, line := range strings.Split(haystack, "\n") {
		if line == needle {
			return true
		}
	}
	return false
}
