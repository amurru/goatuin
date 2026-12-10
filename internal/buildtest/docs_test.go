package buildtest

// P4-04's doc completeness check (blueprint 3.12): every public doc exists,
// is non-stub, and is linked from the README; the README carries the
// provability labels and the headline security notes; and every ADR the README
// indexes exists on disk. The CONFIG.md key cross-check against
// internal/config is a review checklist (the decoder validates a raw TOML
// document, so there are no struct tags to reflect over).

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// publicDocs are the six non-stub public documents (3.12).
var publicDocs = []string{
	"CONFIG.md",
	"PROTOCOL.md",
	"ADMIN.md",
	"SECURITY.md",
	"COMPATIBILITY.md",
	"DEPLOYMENT.md",
}

// stubMarkers are phrases a placeholder page carries; a shipped doc must not.
var stubMarkers = []string{
	"not implemented (P",
	"P4 stub",
	"TBD",
	"TODO:",
}

// repoRoot resolves the repository root from this package's directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

// TestPublicDocsCompleteAndLinked is the "all six non-stub, cross-checked,
// and linked" acceptance.
func TestPublicDocsCompleteAndLinked(t *testing.T) {
	root := repoRoot(t)
	readmeBytes, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(readmeBytes)

	for _, name := range publicDocs {
		path := filepath.Join(root, "docs", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("docs/%s: missing (every public doc must exist): %v", name, err)
			continue
		}
		text := string(data)
		if lines := strings.Count(text, "\n"); lines < 30 {
			t.Errorf("docs/%s has %d lines; a stub does not count as a public doc", name, lines)
		}
		for _, marker := range stubMarkers {
			if strings.Contains(text, marker) {
				t.Errorf("docs/%s still carries stub marker %q", name, marker)
			}
		}
		if !strings.Contains(readme, "docs/"+name) {
			t.Errorf("README.md does not link docs/%s (3.12: all six linked)", name)
		}
	}
}

// TestReadmeCarriesParityLabelsAndSecurityNotes is the README grep checklist:
// the provability labels (review item 16) and the headline security notes.
func TestReadmeCarriesParityLabelsAndSecurityNotes(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(data)

	for _, want := range []string{
		// Provability labels (review item 16).
		"differentially tested against the running original",
		"transcribed upstream sources",
		"documented-shape conformance",
		"canned-fixture coverage",
		// Security notes.
		"bearer",
		"Argon2id",
		"CSRF",
		"redacted",
		"admin-session-gated",
		"no open-by-default residual",
		"link-local",
		"playground",
		"max_tokens",
		"300 seconds",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not contain %q (P4-04 provability label / security note)", want)
		}
	}
}

// TestReadmeADRsExist checks that every ADR the README indexes is on disk
// (3.12: every ADR referenced by 3.12/3.13 exists under docs/adr/).
func TestReadmeADRsExist(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	adrPattern := regexp.MustCompile(`docs/adr/[0-9a-z-]+\.md`)
	matches := adrPattern.FindAllString(string(data), -1)
	if len(matches) == 0 {
		t.Fatal("README.md indexes no ADRs; the ADR index is required")
	}
	seen := map[string]bool{}
	for _, match := range matches {
		if seen[match] {
			continue
		}
		seen[match] = true
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(match))); err != nil {
			t.Errorf("README.md links %s but the file does not exist: %v", match, err)
		}
	}
}
