package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests pin the licensing baseline required by P0-01. They live next to
// the only command so `go test ./...` exercises them.

// canonicalApache2SHA256 is the SHA-256 of the canonical Apache License 2.0
// text. Source of truth: the SPDX license-list-data copy of Apache-2.0
// (https://spdx.org/licenses/Apache-2.0.txt), which is byte-identical to
// https://www.apache.org/licenses/LICENSE-2.0.txt. That canonical text is
// 11358 bytes long.
//
// P0-01 requires the repository LICENSE to be byte-identical to this text,
// not merely to contain its marker phrases, so this test compares the exact
// bytes. If this fails while the text still reads as Apache-2.0, the LICENSE
// has been reflowed or edited and must be replaced with the canonical file.
const (
	canonicalApache2SHA256 = "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"
	canonicalApache2Bytes  = 11358
)

func TestLicenseIsApache20(t *testing.T) {
	data, err := os.ReadFile("../../LICENSE")
	if err != nil {
		t.Fatalf("read LICENSE: %v", err)
	}

	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	if gotHash != canonicalApache2SHA256 || len(data) != canonicalApache2Bytes {
		t.Fatalf(
			"LICENSE is not byte-identical to the canonical Apache-2.0 text (SPDX):\n"+
				"  expected sha256=%s length=%d\n"+
				"  actual   sha256=%s length=%d",
			canonicalApache2SHA256, canonicalApache2Bytes,
			gotHash, len(data),
		)
	}
}

func TestNoticeCreditsAtuinsh(t *testing.T) {
	data, err := os.ReadFile("../../NOTICE")
	if err != nil {
		t.Fatalf("read NOTICE: %v", err)
	}
	notice := string(data)

	wantMarkers := []string{
		"atuinsh/atuin-ai-core@v0.4.0",
		"atuinsh/atuin-ai",
		"prompt",
		"tool",
		"fixtures",
	}
	for _, marker := range wantMarkers {
		if !strings.Contains(notice, marker) {
			t.Errorf("NOTICE does not contain %q", marker)
		}
	}
}

// P0-01 acceptance: the six public doc stubs and the ADR template exist, and
// the README index links all six. The content is owned by later phases; this
// test pins only that the scaffold is present and discoverable (3.12).
func TestDocsSkeletonExistsAndIsLinked(t *testing.T) {
	root := filepath.Join("..", "..")
	readmeBytes, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(readmeBytes)

	for _, name := range []string{
		"CONFIG.md",
		"PROTOCOL.md",
		"ADMIN.md",
		"SECURITY.md",
		"COMPATIBILITY.md",
		"DEPLOYMENT.md",
	} {
		path := filepath.Join(root, "docs", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.TrimSpace(string(data)) == "" {
			t.Errorf("%s is empty; P0-01 requires a titled stub", path)
		}
		if !strings.HasPrefix(string(data), "# ") {
			t.Errorf("%s does not start with a level-one title", path)
		}
		if link := "](docs/" + name + ")"; !strings.Contains(readme, link) {
			t.Errorf("README.md does not link %s (looked for %q)", name, link)
		}
	}

	adrPath := filepath.Join(root, "docs", "adr", "0000-template.md")
	adrBytes, err := os.ReadFile(adrPath)
	if err != nil {
		t.Fatalf("read %s: %v", adrPath, err)
	}
	adr := strings.ToLower(string(adrBytes))
	for _, section := range []string{"context", "decision", "consequences", "rejected"} {
		if !strings.Contains(adr, section) {
			t.Errorf("ADR template %s is missing the %q section", adrPath, section)
		}
	}
}

// P0 DoD (3.12): every P0 spec has a CHANGELOG [Unreleased] entry. The
// structural check (make check-changelog) cannot know the spec list, so this
// test pins it mechanically: P0-06 lives under Security, the rest under Added
// or Changed, but all 21 IDs must appear.
func TestChangelogCoversEveryP0Spec(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	changelog := string(data)

	for spec := 1; spec <= 21; spec++ {
		id := fmt.Sprintf("P0-%02d", spec)
		if !strings.Contains(changelog, id) {
			t.Errorf("CHANGELOG.md has no entry mentioning %s", id)
		}
	}
}
