package buildtest

// Mechanical enforcement of blueprint 3.2's net/http confinement (P1-13).
// The Go toolchain cannot express "this import is allowed only in these
// packages", so the allowlist below is the single source of truth for both the
// tree scan and the predicate tests. Widening it requires an ADR (0010) plus a
// CHANGELOG entry; the pinned table test fails on an undocumented change.

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// allowedHTTPImports is the pinned allowlist of packages (path-segment
// prefixes) permitted to import net/http per blueprint 3.2. Each entry matches
// either the exact directory or any subpackage below it. Test files are exempt
// separately (httptest is expected); see ScanHTTPBoundary.
var allowedHTTPImports = []string{
	"internal/httpapi",
	"internal/admin",
	"internal/provider/openaiendpoint",
	"internal/provider/responses",
	"internal/provider/transport",
	"internal/engine/driver",
	"internal/client/aiclient",
}

// HTTPBoundaryViolation describes one package importing net/http outside the
// allowlist.
type HTTPBoundaryViolation struct {
	// Package is the module-relative package path that contains the import.
	Package string
	// File is the module-relative file path.
	File string
	// Line is the 1-based source line of the import.
	Line int
}

// Error renders the failure in the wording required by blueprint 3.2/P1-13:
// it names the offending package, file, and line, and cites the rule.
func (v HTTPBoundaryViolation) Error() string {
	return fmt.Sprintf(
		"package %s imports net/http; net/http is confined to the HTTP surface per 3.2 - see docs/BLUEPRINT.md (at %s:%d)",
		v.Package, v.File, v.Line,
	)
}

// CheckHTTPBoundary enforces 3.2's net/http confinement over the tree rooted at
// start: only packages matched by allowedHTTPImports may import net/http. Test
// files are exempt. The returned error names every offending package and
// file:line.
func CheckHTTPBoundary(start string) error {
	violations, err := ScanHTTPBoundary(start)
	if err != nil {
		return err
	}
	if len(violations) == 0 {
		return nil
	}

	lines := make([]string, len(violations))
	for i, violation := range violations {
		lines[i] = violation.Error()
	}
	return errors.New(strings.Join(lines, "\n"))
}

// ScanHTTPBoundary walks every package under start and returns the net/http
// confinement violations it finds. Directories named testdata, vendor,
// node_modules, and dot-directories are skipped unless they are the scan root
// itself (so the negative-fixture test can point at a fixture under testdata).
// Test files are exempt. The module root (the nearest ancestor containing
// go.mod) determines package names.
func ScanHTTPBoundary(start string) ([]HTTPBoundaryViolation, error) {
	absStart, err := filepath.Abs(start)
	if err != nil {
		return nil, fmt.Errorf("resolve scan root %q: %w", start, err)
	}
	moduleRoot, err := findModuleRoot(absStart)
	if err != nil {
		return nil, err
	}
	moduleName, err := readModuleName(moduleRoot)
	if err != nil {
		return nil, err
	}

	var violations []HTTPBoundaryViolation
	fset := token.NewFileSet()

	err = filepath.WalkDir(absStart, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if file != absStart && skipDirectory(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}

		relDir, err := filepath.Rel(moduleRoot, filepath.Dir(file))
		if err != nil {
			return fmt.Errorf("resolve package path for %s: %w", file, err)
		}
		relDir = filepath.ToSlash(relDir)
		if httpBoundaryAllowed(relDir) {
			return nil
		}

		pkg := relDir
		if relDir == "." {
			pkg = moduleName
		}

		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", file, err)
		}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if importPath != "net/http" {
				continue
			}

			relFile, err := filepath.Rel(moduleRoot, file)
			if err != nil {
				return fmt.Errorf("resolve file path for %s: %w", file, err)
			}
			violations = append(violations, HTTPBoundaryViolation{
				Package: pkg,
				File:    filepath.ToSlash(relFile),
				Line:    fset.Position(spec.Pos()).Line,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Package != violations[j].Package {
			return violations[i].Package < violations[j].Package
		}
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		return violations[i].Line < violations[j].Line
	})
	return violations, nil
}

// httpBoundaryAllowed reports whether relDir is on the pinned allowlist.
func httpBoundaryAllowed(relDir string) bool {
	return matchesAllowedHTTP(relDir, allowedHTTPImports)
}

// matchesAllowedHTTP applies the path-segment-prefix rule: an entry matches the
// exact directory or any package below it, never a sibling with a shared name
// prefix (internal/tools must not match internal/toolsomething).
func matchesAllowedHTTP(relDir string, allowlist []string) bool {
	for _, prefix := range allowlist {
		if relDir == prefix || strings.HasPrefix(relDir, prefix+"/") {
			return true
		}
	}
	return false
}
