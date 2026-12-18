package buildtest

// Package-boundary invariants from blueprint 3.2 / the P0 definition of done.
// These are mechanical replacements for the review checklist item: the Go
// toolchain does not enforce import direction, so a silent regression here
// would otherwise ride review only.

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestPackageBoundaryRules enforces three P0 guardrails:
//
//  1. internal/protocol is a leaf: it may import only its own subpackages and
//     internal/domain/usage.
//  2. net/http appears only in the packages pinned by allowedHTTPImports
//     (enforced by the named CheckHTTPBoundary scan, so there is one allowlist).
//  3. nothing below the HTTP surface imports internal/httpapi or internal/admin.
//     cmd/goatuin is the composition root (blueprint 3.2: it depends on "all
//     internal/*"), so it may import the HTTP surface; it is still forbidden to
//     import net/http (rule 2 / P1-13).
//
// Only non-test files are checked: tests are allowed to import httptest and
// net/http to exercise the surface.
func TestPackageBoundaryRules(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	module, err := readModuleName(root)
	if err != nil {
		t.Fatalf("read module name: %v", err)
	}

	// The net/http arm delegates to the named P1-13 scan: one implementation,
	// one allowlist (allowedHTTPImports).
	if err := CheckHTTPBoundary(root); err != nil {
		t.Errorf("net/http boundary (3.2/P1-13):\n%v", err)
	}

	packages := packageImports(t, root)

	for relDir, imports := range packages {
		slashDir := filepath.ToSlash(relDir)
		for _, importPath := range imports {
			if strings.HasPrefix(slashDir, "internal/protocol") {
				if strings.HasPrefix(importPath, module+"/internal/") {
					relative := strings.TrimPrefix(importPath, module+"/")
					if !strings.HasPrefix(relative, "internal/protocol/") && relative != "internal/domain/usage" {
						t.Errorf("%s imports %s; internal/protocol is a leaf (3.2/D27)", slashDir, relative)
					}
				}
			}

			if strings.HasPrefix(slashDir, "internal/domain") && strings.HasPrefix(importPath, module+"/internal/") {
				relative := strings.TrimPrefix(importPath, module+"/")
				if !strings.HasPrefix(relative, "internal/domain/") &&
					relative != "internal/domain" &&
					!strings.HasPrefix(relative, "internal/protocol/") &&
					relative != "internal/protocol" {
					t.Errorf("%s imports %s; domain packages may depend only on internal/domain and internal/protocol types (3.2)", slashDir, relative)
				}
			}

			if strings.HasPrefix(importPath, module+"/internal/httpapi") ||
				strings.HasPrefix(importPath, module+"/internal/admin") {
				if belowHTTPSurface(slashDir) {
					relative := strings.TrimPrefix(importPath, module+"/")
					t.Errorf("%s imports %s; import direction is one-way below the HTTP surface (3.2)", slashDir, relative)
				}
			}

			// 4. The client and server halves never import each other.
			//    The client may use the protocol leaf and observability; cmd
			//    packages are composition roots and may depend on either.
			if strings.HasPrefix(slashDir, "internal/client") {
				if strings.HasPrefix(importPath, module+"/internal/") {
					relative := strings.TrimPrefix(importPath, module+"/")
					shared := strings.HasPrefix(relative, "internal/client/") ||
						strings.HasPrefix(relative, "internal/protocol") ||
						relative == "internal/observability" ||
						strings.HasPrefix(relative, "internal/observability/")
					if !shared {
						t.Errorf("%s imports %s; client packages may import only internal/client, internal/protocol, and internal/observability (docs/CLIENT-PORT-PLAN.md D2)", slashDir, relative)
					}
				}
			} else if strings.HasPrefix(slashDir, "internal/") &&
				strings.HasPrefix(importPath, module+"/internal/client") {
				relative := strings.TrimPrefix(importPath, module+"/")
				t.Errorf("%s imports %s; server packages must not depend on the client (docs/CLIENT-PORT-PLAN.md D2)", slashDir, relative)
			}
		}
	}
}

// TestBoundaryPredicatesRejectViolations pins the allow/deny tables the tree
// scan depends on, so a future allowlist widening fails a direct assertion
// even before a violating package exists.
func TestBoundaryPredicatesRejectViolations(t *testing.T) {
	allowedHTTP := []string{
		"internal/httpapi",
		"internal/httpapi/controller",
		"internal/httpapi/sse",
		"internal/httpapi/transport",
		"internal/admin",
		"internal/admin/login",
		"internal/provider/openaiendpoint",
		"internal/provider/responses",
		"internal/provider/transport",
		"internal/engine/driver",
		"internal/client/aiclient",
	}
	for _, dir := range allowedHTTP {
		if !httpBoundaryAllowed(dir) {
			t.Errorf("httpBoundaryAllowed(%q) = false, want true", dir)
		}
	}
	for _, dir := range []string{
		"internal/webtools",
		"internal/observability",
		"internal/tools",
		"internal/protocol",
		"internal/protocol/text",
		"internal/engine/loop",
		"internal/engine/stream",
		"internal/domain/prompt",
		"internal/provider",
		"internal/provider/openaicompat",
		"internal/provider/openaiendpoint2",
		"internal/httpapix",
		"internal/adminish",
		"internal/buildtest",
		"internal/client/tools",
		"cmd/goatuin",
		"cmd/atuin-ai",
	} {
		if httpBoundaryAllowed(dir) {
			t.Errorf("httpBoundaryAllowed(%q) = true, want false (3.2 confinement)", dir)
		}
	}

	for _, dir := range []string{"internal/webtools", "internal/domain/prompt", "internal/engine/loop"} {
		if !belowHTTPSurface(dir) {
			t.Errorf("belowHTTPSurface(%q) = false, want true", dir)
		}
	}
	for _, dir := range []string{"internal/httpapi", "internal/httpapi/sse", "internal/admin", "internal/admin/login", "cmd/goatuin"} {
		if belowHTTPSurface(dir) {
			t.Errorf("belowHTTPSurface(%q) = true, want false", dir)
		}
	}
}

// TestHTTPBoundaryAllowlistPinned pins the exact allowlist. Widening it is an
// ADR-governed decision (docs/adr/0010), so an undocumented change must fail
// here even before a violating package demonstrates the leak.
func TestHTTPBoundaryAllowlistPinned(t *testing.T) {
	want := []string{
		"internal/httpapi",
		"internal/admin",
		"internal/provider/openaiendpoint",
		"internal/provider/responses",
		"internal/provider/transport",
		"internal/engine/driver",
		"internal/client/aiclient",
	}
	if len(allowedHTTPImports) != len(want) {
		t.Fatalf("allowedHTTPImports = %v, want exactly %v (amend only via ADR 0010)", allowedHTTPImports, want)
	}
	for i := range want {
		if allowedHTTPImports[i] != want[i] {
			t.Fatalf("allowedHTTPImports[%d] = %q, want %q (amend only via ADR 0010)", i, allowedHTTPImports[i], want[i])
		}
	}
}

// TestHTTPBoundaryRemovingAllowlistEntryFails is the mutation tooth: an
// allowlisted package that imports net/http becomes a violation as soon as its
// entry leaves the table.
func TestHTTPBoundaryRemovingAllowlistEntryFails(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/staged\n\ngo 1.25\n")
	writeTestFile(t, filepath.Join(root, "internal", "httpapi", "server.go"),
		"package httpapi\n\nimport \"net/http\"\n\nvar _ = http.StatusOK\n")

	if err := CheckHTTPBoundary(root); err != nil {
		t.Fatalf("CheckHTTPBoundary() rejected an allowlisted package: %v", err)
	}

	trimmed := make([]string, 0, len(allowedHTTPImports))
	for _, prefix := range allowedHTTPImports {
		if prefix != "internal/httpapi" {
			trimmed = append(trimmed, prefix)
		}
	}
	if matchesAllowedHTTP("internal/httpapi", trimmed) {
		t.Fatal("matchesAllowedHTTP(internal/httpapi) = true after removing its allowlist entry")
	}
}

// TestHTTPBoundaryAllowsTestFiles proves _test.go is the only exemption:
// httptest-backed tests may import net/http even in a pure package.
func TestHTTPBoundaryAllowsTestFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/staged\n\ngo 1.25\n")
	writeTestFile(t, filepath.Join(root, "internal", "webtools", "tool_test.go"),
		"package webtools\n\nimport \"net/http\"\n\nvar _ = http.StatusOK\n")

	if err := CheckHTTPBoundary(root); err != nil {
		t.Fatalf("CheckHTTPBoundary() rejected an exempt _test.go file: %v", err)
	}
}

// TestMakefileComposesBoundaryCheck pins the CI wiring: `make lint` must run
// both the exec and boundary checks, and check-boundary must select the named
// real-tree test.
func TestMakefileComposesBoundaryCheck(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(wd, "..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	makefile := string(data)
	for _, want := range []string{
		"check-boundary:",
		"TestHTTPBoundary",
		"lint: check-changelog check-exec check-boundary",
	} {
		if !strings.Contains(makefile, want) {
			t.Errorf("Makefile does not contain %q; check-boundary must be composed into lint (3.2/P1-13)", want)
		}
	}
}

// TestHTTPBoundary is the real-tree gate. `make check-boundary` runs this test
// directly, and plain `go test ./...` runs it with the rest of the package
// (blueprint 3.2/P1-13).
func TestHTTPBoundary(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))

	if err := CheckHTTPBoundary(root); err != nil {
		t.Fatalf("net/http boundary check failed (3.2/P1-13):\n%v", err)
	}
}

// TestHTTPBoundaryRejectsStagedFixture proves the check has teeth: the fixture
// lives under testdata so the Go toolchain never builds it, and the scan
// pointed directly at that root must name the fixture package and cite 3.2.
func TestHTTPBoundaryRejectsStagedFixture(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	fixture := filepath.Join(wd, "testdata", "violating", "httpboundary")

	violations, err := ScanHTTPBoundary(fixture)
	if err != nil {
		t.Fatalf("ScanHTTPBoundary(%s): %v", fixture, err)
	}
	if len(violations) != 1 {
		t.Fatalf("ScanHTTPBoundary(%s) = %+v, want exactly one violation", fixture, violations)
	}
	violation := violations[0]
	if !strings.Contains(violation.Package, "internal/buildtest/testdata/violating/httpboundary/bad") {
		t.Errorf("violation package = %q, want it to name the staged fixture", violation.Package)
	}
	if violation.Line != 6 {
		t.Errorf("violation line = %d, want the net/http import line 6", violation.Line)
	}

	err = CheckHTTPBoundary(fixture)
	if err == nil {
		t.Fatal("CheckHTTPBoundary(fixture) = nil, want a failure for the staged violating package")
	}
	message := err.Error()
	t.Logf("staged fixture correctly rejected:\n%s", message)
	for _, substring := range []string{
		"package ",
		"internal/buildtest/testdata/violating/httpboundary/bad",
		"imports net/http",
		"3.2",
		"docs/BLUEPRINT.md",
		"bad.go:6",
	} {
		if !strings.Contains(message, substring) {
			t.Errorf("CheckHTTPBoundary(fixture) error = %q, want it to contain %q", message, substring)
		}
	}
}

// TestSafetyScannerSingleConsumer pins P0-06's advisory-only rule structurally:
// the scanner's only production consumer is the SSE suggest_command
// escalation. If another package imported it, that would be a new code path
// that could block or rewrite a tool call, which the spec forbids.
func TestSafetyScannerSingleConsumer(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	module, err := readModuleName(root)
	if err != nil {
		t.Fatalf("read module name: %v", err)
	}

	safetyImport := module + "/internal/domain/safety"
	var consumers []string
	for dir, imports := range packageImports(t, root) {
		for _, importPath := range imports {
			if importPath == safetyImport {
				consumers = append(consumers, filepath.ToSlash(dir))
			}
		}
	}
	sort.Strings(consumers)

	want := "internal/httpapi/sse"
	if len(consumers) != 1 || consumers[0] != want {
		t.Fatalf("safety scanner consumers = %v, want exactly [%s] (P0-06 advisory-only)", consumers, want)
	}
}

// belowHTTPSurface reports whether relDir is an internal layer below the HTTP
// surface. cmd/goatuin is the composition root, not a lower layer, so it is not
// included; it may import the surface but still may not import net/http.
func belowHTTPSurface(relDir string) bool {
	for _, prefix := range []string{"internal/httpapi", "internal/admin"} {
		if relDir == prefix || strings.HasPrefix(relDir, prefix+"/") {
			return false
		}
	}
	return strings.HasPrefix(relDir, "internal/")
}

// packageImports maps each package directory (module-relative) to the import
// paths of its non-test Go files.
func packageImports(t *testing.T, root string) map[string][]string {
	t.Helper()
	packages := make(map[string][]string)
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && skipDirectory(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}

		parsed, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}

		relDir, relErr := filepath.Rel(root, filepath.Dir(path))
		if relErr != nil {
			return relErr
		}
		for _, spec := range parsed.Imports {
			importPath, unquoteErr := strconv.Unquote(spec.Path.Value)
			if unquoteErr != nil {
				continue
			}
			packages[relDir] = append(packages[relDir], importPath)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	for dir := range packages {
		sort.Strings(packages[dir])
	}
	return packages
}
