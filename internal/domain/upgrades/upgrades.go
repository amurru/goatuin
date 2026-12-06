// Package upgrades ports the client-upgrade nudges used by the system prompt:
// each entry describes a CLI capability added in a given version.
package upgrades

import (
	"math/big"
	"strconv"
	"strings"
)

// Order is the result of comparing two semantic versions.
type Order int

const (
	Lt Order = iota
	Eq
	Gt
)

// Semver is a parsed `major.minor.patch[-prerelease]` version. Build metadata
// is stripped at parse time.
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease *string
}

type upgrade struct {
	Version     string
	Description string
}

// upgradeTable is transcribed verbatim from domain/upgrades.gleam @ v0.4.0.
func upgradeTable() []upgrade {
	return []upgrade{
		{
			Version: "18.14.0",
			Description: "Added the ability for Atuin AI to search the user's Atuin history directly, rather than by suggesting a command.\n" +
				"Recommend upgrading if the user asks you about their command history and having direct access would help you fulfill the request.",
		},
		{
			Version: "18.15.0",
			Description: "Added the ability for users to resume prior conversations, and automatically resumes within a timeframe, allowing natural followups to prior invocations of the app.\n" +
				"Recommend upgrading if the user asks you something like \"What did we talk about last time?\" or \"Please continue\" or \"What's next?\" or similar.",
		},
		{
			Version: "18.16.0",
			Description: "Added the ability for Atuin AI to read, write, and edit files, as well as execute commands with user approval.\n" +
				"This allows Atuin AI to perform a much wider range of tasks, like \"Edit my .bashrc to add a new alias\" or \"Create a Python script that prints the current date and time every minute\".",
		},
	}
}

// UpgradesSince returns formatted upgrade notes for everything newer than the
// client's version. A nil version (client version unknown) returns all of
// them; an unparseable version returns none.
func UpgradesSince(version *string) []string {
	table := upgradeTable()
	notes := make([]string, 0, len(table))

	if version == nil {
		for _, entry := range table {
			notes = append(notes, formatUpgrade(entry))
		}
		return notes
	}

	client, ok := Parse(*version)
	if !ok {
		return notes
	}

	for _, entry := range table {
		entryVersion, ok := Parse(entry.Version)
		if !ok {
			continue
		}
		if Compare(entryVersion, client) == Gt {
			notes = append(notes, formatUpgrade(entry))
		}
	}
	return notes
}

// Parse parses a `major.minor.patch[-prerelease][+build]` version string. All
// three numeric parts are required, matching Elixir's Version.parse/1.
func Parse(version string) (Semver, bool) {
	if core, _, found := strings.Cut(version, "+"); found {
		version = core
	}

	var prerelease *string
	core := version
	if before, after, found := strings.Cut(version, "-"); found {
		core = before
		prerelease = &after
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Semver{}, false
	}

	major, ok := parseInt(parts[0])
	if !ok {
		return Semver{}, false
	}
	minor, ok := parseInt(parts[1])
	if !ok {
		return Semver{}, false
	}
	patch, ok := parseInt(parts[2])
	if !ok {
		return Semver{}, false
	}

	return Semver{Major: major, Minor: minor, Patch: patch, Prerelease: prerelease}, true
}

// Compare orders two semantic versions.
func Compare(a, b Semver) Order {
	if order := compareInt(a.Major, b.Major); order != Eq {
		return order
	}
	if order := compareInt(a.Minor, b.Minor); order != Eq {
		return order
	}
	if order := compareInt(a.Patch, b.Patch); order != Eq {
		return order
	}
	return comparePrerelease(a.Prerelease, b.Prerelease)
}

// comparePrerelease applies the Semver rule that a release outranks any
// prerelease of the same version.
func comparePrerelease(a, b *string) Order {
	switch {
	case a == nil && b == nil:
		return Eq
	case a == nil:
		return Gt
	case b == nil:
		return Lt
	default:
		return compareIdentifiers(strings.Split(*a, "."), strings.Split(*b, "."))
	}
}

// compareIdentifiers compares prerelease identifiers one by one: numeric
// identifiers compare numerically and rank below alphanumeric ones, and a
// shorter identifier list ranks below a longer one it prefixes.
func compareIdentifiers(a, b []string) Order {
	for index := 0; index < len(a) && index < len(b); index++ {
		if order := compareIdentifier(a[index], b[index]); order != Eq {
			return order
		}
	}
	switch {
	case len(a) == len(b):
		return Eq
	case len(a) < len(b):
		return Lt
	default:
		return Gt
	}
}

func compareIdentifier(a, b string) Order {
	aNumber, aNumeric := numericIdentifier(a)
	bNumber, bNumeric := numericIdentifier(b)
	switch {
	case aNumeric && bNumeric:
		return orderOf(aNumber.Cmp(bNumber))
	case aNumeric:
		return Lt
	case bNumeric:
		return Gt
	default:
		return orderOf(strings.Compare(a, b))
	}
}

func formatUpgrade(entry upgrade) string {
	return "- v" + entry.Version + "\n" + indentLines(entry.Description) + "\n"
}

// indentLines trims the description, indents every line two spaces, and
// strips repeated trailing "  \n" suffixes.
func indentLines(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for index := range lines {
		lines[index] = "  " + lines[index]
	}
	indented := strings.Join(lines, "\n")
	for strings.HasSuffix(indented, "  \n") {
		indented = strings.TrimSuffix(indented, "  \n")
	}
	return indented
}

func numericIdentifier(value string) (*big.Int, bool) {
	if value == "" {
		return nil, false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return nil, false
		}
	}
	number, ok := new(big.Int).SetString(value, 10)
	return number, ok
}

func orderOf(comparison int) Order {
	switch {
	case comparison < 0:
		return Lt
	case comparison > 0:
		return Gt
	default:
		return Eq
	}
}

func compareInt(a, b int) Order {
	switch {
	case a < b:
		return Lt
	case a > b:
		return Gt
	default:
		return Eq
	}
}

func parseInt(value string) (int, bool) {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return parsed, true
}
