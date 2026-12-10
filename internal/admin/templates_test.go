package admin

// Template-safety grep (P3-04 acceptance): no production Go file or template
// may mark content trusted (template.HTML) and no template may carry an inline
// event handler or inline script/style - the CSP forbids them and autoescaping
// is the whole point of html/template here. _test.go files are exempt, which
// keeps this test's own needles out of the scan.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminTemplatesHaveNoTrustedHTMLOrInlineHandlers(t *testing.T) {
	forbidden := []string{
		"template.HTML",
		"onerror=",
		"onerror =",
	}
	templateForbidden := []string{
		"<style",
		"style=\"",
	}

	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		isTemplate := strings.HasSuffix(path, ".gohtml")
		if !isTemplate && !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		for _, needle := range forbidden {
			if strings.Contains(text, needle) {
				t.Errorf("%s contains forbidden %q (P3-04: no template.HTML, no inline handlers)", path, needle)
			}
		}
		if isTemplate {
			for _, needle := range templateForbidden {
				if strings.Contains(text, needle) {
					t.Errorf("%s contains forbidden %q (P3-04: CSP has no inline scripts/styles)", path, needle)
				}
			}
			// An external <script src=...> is the sanctioned static-JS asset
			// (P3-09 playground.js; CSP script-src 'self'); an inline script
			// (no src) is what the CSP forbids.
			for _, rest := range strings.Split(text, "<script")[1:] {
				tag := rest
				if end := strings.IndexByte(rest, '>'); end >= 0 {
					tag = rest[:end]
				}
				if !strings.Contains(tag, "src=") {
					t.Errorf("%s contains an inline <script> (P3-04: CSP has no inline scripts)", path)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan admin sources: %v", err)
	}
}
