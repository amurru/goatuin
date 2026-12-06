package main

import (
	"strings"
	"testing"
)

const validChangelog = `# Changelog

## [Unreleased]

### Added

### Changed

### Deprecated

### Removed

### Fixed

### Security
`

func TestValidateAcceptsValidChangelog(t *testing.T) {
	if err := validate([]byte(validChangelog)); err != nil {
		t.Fatalf("validate() error = %v, want nil", err)
	}
}

func TestValidateAcceptsEntriesCommentsAndLinkDefinitions(t *testing.T) {
	content := `# Changelog

## [Unreleased]

<!-- The format is documented here. -->

### Added

- **P0-01**: module scaffold. Divergence: none.

### Changed

### Deprecated

### Removed

### Fixed

### Security

[Unreleased]: https://example.com/compare/v0.1.0...HEAD
`
	if err := validate([]byte(content)); err != nil {
		t.Fatalf("validate() error = %v, want nil", err)
	}
}

func TestValidateRejectsEmptyFile(t *testing.T) {
	if err := validate([]byte(" \n\t\n")); err == nil {
		t.Fatal("validate() error = nil, want failure for an empty changelog")
	}
}

func TestValidateRejectsMissingUnreleased(t *testing.T) {
	if err := validate([]byte("# Changelog\n\n## [1.0.0]\n")); err == nil {
		t.Fatal("validate() error = nil, want failure for a missing [Unreleased] section")
	}
}

func TestValidateRejectsMalformedUnreleasedHeading(t *testing.T) {
	content := strings.Replace(validChangelog, "## [Unreleased]", "## Unreleased", 1)
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for a malformed [Unreleased] heading")
	}
}

func TestValidateRejectsDuplicateUnreleased(t *testing.T) {
	content := validChangelog + "\n## [Unreleased]\n"
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for a duplicate [Unreleased] section")
	}
}

func TestValidateRejectsUnknownCategoryHeading(t *testing.T) {
	content := validChangelog + "\n### Notes\n"
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for an unsupported heading")
	}
}

func TestValidateRejectsMissingCategory(t *testing.T) {
	content := strings.Replace(validChangelog, "\n### Security\n", "\n", 1)
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for a missing category")
	}
}

func TestValidateRejectsDuplicateCategory(t *testing.T) {
	content := strings.Replace(validChangelog, "### Added\n", "### Added\n\n### Added\n", 1)
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for a duplicate category")
	}
}

func TestValidateRejectsContentOutsideCategory(t *testing.T) {
	content := strings.Replace(validChangelog, "### Added\n", "- stray entry\n\n### Added\n", 1)
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for content outside a category")
	}
}

func TestValidateRejectsNonListContentInCategory(t *testing.T) {
	content := strings.Replace(validChangelog, "### Added\n", "### Added\n\nA paragraph.\n", 1)
	if err := validate([]byte(content)); err == nil {
		t.Fatal("validate() error = nil, want failure for non-list content in a category")
	}
}

func TestRealChangelogPasses(t *testing.T) {
	if err := checkFile("../../CHANGELOG.md"); err != nil {
		t.Fatalf("checkFile() error = %v, want nil", err)
	}
}

func TestMalformedFixtureFails(t *testing.T) {
	err := checkFile("testdata/malformed-changelog.md")
	if err == nil {
		t.Fatal("checkFile() error = nil, want failure for the malformed fixture")
	}
	if !strings.Contains(err.Error(), "malformed-changelog.md") {
		t.Fatalf("checkFile() error = %v, want the fixture path in the message", err)
	}
}
