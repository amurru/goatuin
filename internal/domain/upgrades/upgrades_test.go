package upgrades

import (
	"strings"
	"testing"
)

func strPtr(value string) *string { return &value }

func TestUnknownVersionReturnsAll(t *testing.T) {
	all := UpgradesSince(nil)
	if len(all) != 3 {
		t.Fatalf("UpgradesSince(nil) returned %d notes, want 3", len(all))
	}
}

func TestOldVersionReturnsNewerUpgrades(t *testing.T) {
	since := UpgradesSince(strPtr("18.14.0"))
	if len(since) != 2 {
		t.Fatalf("UpgradesSince(18.14.0) returned %d notes, want 2", len(since))
	}
	if !strings.HasPrefix(since[0], "- v18.15.0\n") {
		t.Fatalf("first note = %q, want prefix - v18.15.0", since[0])
	}
}

func TestUpgradesSincePatchOfTableVersion(t *testing.T) {
	since := UpgradesSince(strPtr("18.14.5"))
	if len(since) != 2 {
		t.Fatalf("UpgradesSince(18.14.5) returned %d notes, want 2", len(since))
	}
	if !strings.HasPrefix(since[0], "- v18.15.0\n") {
		t.Fatalf("first note = %q, want prefix - v18.15.0", since[0])
	}
	if !strings.HasPrefix(since[1], "- v18.16.0\n") {
		t.Fatalf("second note = %q, want prefix - v18.16.0", since[1])
	}
}

func TestCurrentVersionReturnsNone(t *testing.T) {
	if notes := UpgradesSince(strPtr("18.16.0")); len(notes) != 0 {
		t.Fatalf("UpgradesSince(18.16.0) returned %d notes, want 0", len(notes))
	}
	if notes := UpgradesSince(strPtr("19.0.0")); len(notes) != 0 {
		t.Fatalf("UpgradesSince(19.0.0) returned %d notes, want 0", len(notes))
	}
}

func TestInvalidVersionReturnsNone(t *testing.T) {
	for _, version := range []string{"not-a-version", "18.14"} {
		if notes := UpgradesSince(strPtr(version)); len(notes) != 0 {
			t.Fatalf("UpgradesSince(%q) returned %d notes, want 0", version, len(notes))
		}
	}
}

func TestFormatIndentsDescription(t *testing.T) {
	since := UpgradesSince(strPtr("18.15.0"))
	if len(since) == 0 {
		t.Fatal("UpgradesSince(18.15.0) returned no notes")
	}
	lines := strings.Split(since[0], "\n")
	if lines[0] != "- v18.16.0" {
		t.Fatalf("first line = %q, want - v18.16.0", lines[0])
	}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			t.Fatalf("description line %q is not indented by two spaces", line)
		}
	}
}

func TestFormatStartsIndentedAndHasNoTrailingIndent(t *testing.T) {
	note := UpgradesSince(strPtr("18.13.0"))[0]
	if !strings.HasPrefix(note, "- v18.14.0\n  ") {
		t.Fatalf("note = %q, want start - v18.14.0\\n  ", note)
	}
	if strings.HasSuffix(note, "  \n") {
		t.Fatalf("note = %q, want no trailing indented newline", note)
	}
}

func TestUpgradeNoteBytes(t *testing.T) {
	want := "- v18.14.0\n" +
		"  Added the ability for Atuin AI to search the user's Atuin history directly, rather than by suggesting a command.\n" +
		"  Recommend upgrading if the user asks you about their command history and having direct access would help you fulfill the request.\n"
	if got := UpgradesSince(strPtr("18.13.9"))[0]; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

func TestPrereleaseOfTableVersionStillGetsUpgrade(t *testing.T) {
	// 18.16.0-beta.1 < 18.16.0, so the 18.16.0 note is included.
	if since := UpgradesSince(strPtr("18.16.0-beta.1")); len(since) != 1 {
		t.Fatalf("UpgradesSince(18.16.0-beta.1) returned %d notes, want 1", len(since))
	}
}

func TestPrereleaseOfMiddleTableVersion(t *testing.T) {
	// 18.15.0-beta < 18.15.0 and < 18.16.0: both notes are included.
	since := UpgradesSince(strPtr("18.15.0-beta"))
	if len(since) != 2 {
		t.Fatalf("UpgradesSince(18.15.0-beta) returned %d notes, want 2", len(since))
	}
	if !strings.HasPrefix(since[0], "- v18.15.0\n") {
		t.Fatalf("first note = %q, want prefix - v18.15.0", since[0])
	}
}

func TestSemverCompare(t *testing.T) {
	a, ok := Parse("1.2.3")
	if !ok {
		t.Fatal("Parse(1.2.3) failed")
	}
	b, ok := Parse("1.2.4")
	if !ok {
		t.Fatal("Parse(1.2.4) failed")
	}
	pre, ok := Parse("1.2.4-rc.1")
	if !ok {
		t.Fatal("Parse(1.2.4-rc.1) failed")
	}

	if got := Compare(a, b); got != Lt {
		t.Fatalf("Compare(1.2.3, 1.2.4) = %v, want Lt", got)
	}
	if got := Compare(b, a); got != Gt {
		t.Fatalf("Compare(1.2.4, 1.2.3) = %v, want Gt", got)
	}
	if got := Compare(a, a); got != Eq {
		t.Fatalf("Compare(1.2.3, 1.2.3) = %v, want Eq", got)
	}
	if got := Compare(pre, b); got != Lt {
		t.Fatalf("Compare(1.2.4-rc.1, 1.2.4) = %v, want Lt", got)
	}
	if got := Compare(b, pre); got != Gt {
		t.Fatalf("Compare(1.2.4, 1.2.4-rc.1) = %v, want Gt", got)
	}
}

func TestCompareReleaseOutranksPrerelease(t *testing.T) {
	release := Semver{Major: 18, Minor: 17, Patch: 0}
	prerelease := Semver{Major: 18, Minor: 17, Patch: 0, Prerelease: strPtr("rc.1")}
	if got := Compare(release, prerelease); got != Gt {
		t.Fatalf("Compare(release, prerelease) = %v, want Gt", got)
	}
	if got := Compare(prerelease, release); got != Lt {
		t.Fatalf("Compare(prerelease, release) = %v, want Lt", got)
	}
}

func TestComparePrereleaseIdentifiers(t *testing.T) {
	cases := []struct {
		name string
		a    string
		b    string
		want Order
	}{
		{"numeric below alphanumeric", "1.0.0-1", "1.0.0-alpha", Lt},
		{"numeric compare", "1.0.0-rc.2", "1.0.0-rc.10", Lt},
		{"shorter prefix ranks below", "1.0.0-rc", "1.0.0-rc.1", Lt},
		{"longer prefix ranks above", "1.0.0-rc.1", "1.0.0-rc", Gt},
		{"alphanumeric lexical", "1.0.0-alpha", "1.0.0-beta", Lt},
		{"identical", "1.0.0-rc.1", "1.0.0-rc.1", Eq},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := Parse(tc.a)
			if !ok {
				t.Fatalf("Parse(%q) failed", tc.a)
			}
			b, ok := Parse(tc.b)
			if !ok {
				t.Fatalf("Parse(%q) failed", tc.b)
			}
			if got := Compare(a, b); got != tc.want {
				t.Fatalf("Compare(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestParse(t *testing.T) {
	version, ok := Parse("1.2.3-rc.1+build.5")
	if !ok {
		t.Fatal("Parse(1.2.3-rc.1+build.5) failed")
	}
	if version.Major != 1 || version.Minor != 2 || version.Patch != 3 {
		t.Fatalf("parsed version = %#v, want 1.2.3", version)
	}
	if version.Prerelease == nil || *version.Prerelease != "rc.1" {
		t.Fatalf("prerelease = %v, want rc.1", version.Prerelease)
	}

	buildOnly, ok := Parse("1.2.3+build.5")
	if !ok {
		t.Fatal("Parse(1.2.3+build.5) failed")
	}
	if buildOnly.Prerelease != nil {
		t.Fatalf("prerelease = %v, want nil", buildOnly.Prerelease)
	}

	for _, invalid := range []string{"1.2", "1", "1.2.3.4", "a.b.c", ""} {
		if _, ok := Parse(invalid); ok {
			t.Fatalf("Parse(%q) succeeded, want failure", invalid)
		}
	}
}
