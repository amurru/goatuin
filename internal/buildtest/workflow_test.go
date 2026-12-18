package buildtest

// P4-03's release matrix is a contract (D23): linux/amd64 and linux/arm64
// only, GHCR multi-arch image push, and release notes generated from the
// CHANGELOG's released section. The blueprint's acceptance asks for a grep
// test so a matrix creep fails loudly here instead of shipping a stray
// darwin/windows artifact.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readWorkflow reads one workflow file from the repository root.
func readWorkflow(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// yamlBlock returns the indented block that follows the first line whose
// trimmed text equals key (for example "matrix:"). Blank lines stay in the
// block; the block ends at the first non-blank line indented no deeper than
// the key itself.
func yamlBlock(source, key string) string {
	lines := strings.Split(source, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != key {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		var block []string
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" {
				block = append(block, next)
				continue
			}
			if len(next)-len(strings.TrimLeft(next, " ")) <= indent {
				break
			}
			block = append(block, next)
		}
		return strings.Join(block, "\n")
	}
	return ""
}

// TestReleaseWorkflowMatrixPinned is the "matrix creep fails loudly"
// acceptance: the release workflow builds exactly linux/amd64 and
// linux/arm64, pushes the multi-arch image to GHCR, and takes its release
// notes from CHANGELOG.md.
func TestReleaseWorkflowMatrixPinned(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	release := readWorkflow(t, root, "release.yml")

	// D23: comment lines may explain the deferred matrix, real config lines
	// may not name darwin or windows at all.
	for i, line := range strings.Split(release, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		lower := strings.ToLower(trimmed)
		for _, banned := range []string{"darwin", "windows"} {
			if strings.Contains(lower, banned) {
				t.Errorf("release.yml:%d names %q; D23 ships linux only (darwin deferred, windows optional-later)", i+1, banned)
			}
		}
	}

	matrix := yamlBlock(release, "matrix:")
	if matrix == "" {
		t.Fatal("release.yml has no matrix: block")
	}
	if got := strings.Count(matrix, "goarch:"); got != 2 {
		t.Errorf("release matrix has %d entries, want exactly 2 (linux/amd64 + linux/arm64):\n%s", got, matrix)
	}
	for _, want := range []string{"goarch: amd64", "goarch: arm64"} {
		if got := strings.Count(matrix, want); got != 1 {
			t.Errorf("release matrix has %d %q entries, want exactly 1; matrix:\n%s", got, want, matrix)
		}
	}
	if !strings.Contains(release, "GOOS: linux") {
		t.Error("release.yml does not pin GOOS: linux for the binaries")
	}

	for _, want := range []string{
		"dist/atuin-ai-linux-${{ matrix.goarch }}",
		"dist/atuin-ai-linux-amd64",
		"dist/atuin-ai-linux-arm64",
		"ghcr.io/${GITHUB_REPOSITORY,,}",
		"${{ steps.tags.outputs.image }}",
		"platforms: linux/amd64,linux/arm64",
		"push: true",
		"packages: write",
	} {
		if !strings.Contains(release, want) {
			t.Errorf("release.yml does not contain %q; the multi-arch GHCR image push is required (P4-03)", want)
		}
	}

	for _, want := range []string{
		"CHANGELOG.md",
		"body_path: release-notes.md",
		"no released section",
		// The download must be filtered: the image job's temporary buildx
		// cache artifact otherwise breaks it.
		"pattern: goatuin-linux-*",
	} {
		if !strings.Contains(release, want) {
			t.Errorf("release.yml does not contain %q; release notes must be generated from the CHANGELOG's released section (3.12)", want)
		}
	}
}

// TestCIWorkflowWiring pins the PR gates P4-03 requires: vet, the full test
// suite, one race-detector job over store+admin, `make lint`, the explicit
// changelog gate, and the CGO-free linux/amd64 build.
func TestCIWorkflowWiring(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	ci := readWorkflow(t, root, "ci.yml")

	for _, want := range []string{
		"pull_request:",
		"branches: [main]",
		"go-version-file: go.mod",
		"go vet ./...",
		"go test ./...",
		"go test -race",
		"./internal/store/...",
		"./internal/admin/...",
		"make lint",
		"make check-changelog",
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOARCH=amd64",
		"go build ./cmd/goatuin",
		"go build ./cmd/atuin-ai",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml does not contain %q (P4-03 PR gates)", want)
		}
	}

	for _, pinned := range []string{"actions/checkout@v4", "actions/setup-go@v5"} {
		if !strings.Contains(ci, pinned) {
			t.Errorf("ci.yml does not pin %s", pinned)
		}
	}
}
