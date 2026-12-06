package buildtest

// Blueprint 3.2's single-source surface-helper rule (Revision 5/P1-05): the
// turn-context date layout and the lenient request-context decoder exist
// exactly once, in internal/domain/prompt. cmd/goatuin's -dump-prompt and the
// chat controller both call them. This mechanical check replaces a review
// checklist item; it runs under `go test ./...`.
//
// Only production Go files are scanned: `_test.go` files and testdata fixtures
// are exempt, and docs are not source.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	singleSourcePackage = "internal/domain/prompt"
	dateLayoutLiteral   = "\"January 02, 2006\""
)

var forbiddenContextHelpers = regexp.MustCompile(`(?m)^\s*func\s+(decodePromptContext|lenientContextField)\s*\(`)

func TestSingleSourcePromptHelpers(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))

	var (
		layoutFiles  []string
		layoutCount  int
		offending    []string
		scanFailures []string
	)

	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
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

		data, readErr := os.ReadFile(path)
		if readErr != nil {
			scanFailures = append(scanFailures, readErr.Error())
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			relative = path
		}
		relative = filepath.ToSlash(relative)

		occurrences := strings.Count(string(data), dateLayoutLiteral)
		if occurrences > 0 {
			layoutFiles = append(layoutFiles, relative)
			layoutCount += occurrences
		}

		if matches := forbiddenContextHelpers.FindAllStringSubmatch(string(data), -1); len(matches) > 0 {
			if !strings.HasPrefix(relative, singleSourcePackage+"/") && relative != singleSourcePackage {
				for _, match := range matches {
					offending = append(offending, relative+": func "+match[1])
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(scanFailures) > 0 {
		t.Fatalf("single-source scan failed to read files:\n%s", strings.Join(scanFailures, "\n"))
	}

	if layoutCount != 1 {
		t.Fatalf("found %d occurrences of the date-layout literal %s in production Go files %v; 3.2 requires exactly one, in %s",
			layoutCount, dateLayoutLiteral, layoutFiles, singleSourcePackage)
	}
	if len(layoutFiles) != 1 || !strings.HasPrefix(layoutFiles[0], singleSourcePackage+"/") {
		t.Fatalf("date-layout literal lives in %v; 3.2 requires it only in %s", layoutFiles, singleSourcePackage)
	}

	if len(offending) > 0 {
		t.Fatalf("private request-context decoder copies found outside %s (3.2 single-source rule):\n%s",
			singleSourcePackage, strings.Join(offending, "\n"))
	}

	// The single-source rule also requires the CLI to call the helpers: deleting
	// the cmd rewire must fail this tree assertion, not only the golden tests.
	cmdSource := readPackageSource(t, root, "cmd/goatuin")
	for _, call := range []string{"prompt.DecodeContext(", "prompt.FormatDate("} {
		if !strings.Contains(cmdSource, call) {
			t.Fatalf("cmd/goatuin does not call %s; the P1-05 single-source rewire was removed (3.2)", call)
		}
	}
}

// readPackageSource concatenates the non-test Go files in one module-relative
// directory, so the single-source check can assert call sites as well as the
// absence of copied helpers.
func readPackageSource(t *testing.T, root, relative string) string {
	t.Helper()
	directory := filepath.Join(root, filepath.FromSlash(relative))
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read package %s: %v", relative, err)
	}
	var source strings.Builder
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(directory, entry.Name()))
		if readErr != nil {
			t.Fatalf("read %s/%s: %v", relative, entry.Name(), readErr)
		}
		source.Write(data)
		source.WriteByte('\n')
	}
	return source.String()
}
