package prompt

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/domain/config"
)

// The goldens under testdata/golden/prompt were transcribed by hand from
// domain/prompt.gleam @ atuin-ai-core v0.4.0 (default builder lines 60-185,
// concise builder lines 189-248, plus the helper functions below them). They
// are expectation data: never regenerate them from this package. A byte diff
// here means the implementation (or the transcription) drifted; re-read the
// Gleam source before touching either side.
//
// This is the only system-prompt oracle goatuin has. The seven recorded
// OpenRouter fixtures carry no system prompt - each real capture holds a
// single user message - so they cannot independently pin these bytes
// (review item 15, recorded in P0-11). TestNoFixtureSystemPromptOracle pins
// that negative finding so nobody re-derives the hope later.

const goldenDir = "../../../testdata/golden/prompt"

func strPtr(value string) *string { return &value }

func allClientCapabilities() []string {
	return []string{
		"client_v1_read_file",
		"client_v1_edit_file",
		"client_v1_write_file",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_execute_shell_command",
		"client_v1_load_skill",
		"client_invocations",
	}
}

func fullContext() Context {
	return Context{
		OS:                strPtr("linux"),
		Distro:            strPtr("Fedora 41"),
		Shell:             strPtr("zsh"),
		PreferredLanguage: strPtr("French"),
		PWD:               strPtr("/home/user/project"),
		LastCommand:       strPtr("make test<&>"),
	}
}

func fullSkills() []config.SkillSummary {
	return []config.SkillSummary{
		{Name: "deploy", Description: "Deploy the app <safely>"},
		{Name: "review", Description: "Code review & checks"},
	}
}

func fullUserContexts() []config.UserContext {
	return []config.UserContext{
		{
			FilePath: "/home/user/.config/atuin/TERMINAL.md",
			Content:  "Always use `rg` & prefer <tabs>.",
		},
	}
}

const customSafetyPrompt = "HOST SAFETY: never run rm -rf /."

type goldenScenario struct {
	name    string
	context Context
	config  config.Config
	host    Host
	anchors []string
	absent  []string
}

func goldenScenarios() []goldenScenario {
	full := func() config.Config {
		cfg := config.Default()
		cfg.Capabilities = capabilities.FromList(allClientCapabilities())
		cfg.Skills = fullSkills()
		cfg.SkillsOverflow = strPtr("2 more skills; use `load_skill`.")
		cfg.UserContexts = fullUserContexts()
		return cfg
	}
	concise := func() config.Config {
		cfg := config.Default()
		cfg.PromptFn = strPtr("concise")
		return cfg
	}
	conciseFull := func() config.Config {
		cfg := full()
		cfg.PromptFn = strPtr("concise")
		return cfg
	}
	withVersion := func(cfg config.Config, version string) config.Config {
		cfg.AppVersion = strPtr(version)
		return cfg
	}
	withPreference := func(pref config.RunPreference) config.Config {
		cfg := config.Default()
		cfg.Capabilities = capabilities.FromList([]string{"client_v1_execute_shell_command"})
		cfg.RunPreference = pref
		return cfg
	}
	withOneSkill := func() config.Config {
		cfg := config.Default()
		cfg.Capabilities = capabilities.FromList([]string{"client_v1_load_skill"})
		cfg.Skills = []config.SkillSummary{{Name: "deploy", Description: "Deploy the app"}}
		return cfg
	}

	return []goldenScenario{
		{
			name:    "default_empty",
			context: EmptyContext(),
			config:  config.Default(),
			host:    Host{},
			anchors: []string{
				"You are Atuin's AI assistant, built into the Atuin shell plugin.",
				"## Dangerous Commands",
				"## Safety",
				"Every request includes a <turn_context> block containing the current UTC date",
				"# New Capabilities",
				"The user is running Atuin v(unknown)",
			},
			absent: []string{"## Output Capture (pty-proxy)", "<user_environment>"},
		},
		{
			name:    "default_full",
			context: fullContext(),
			config:  full(),
			host:    Host{SafetyPrompt: customSafetyPrompt},
			anchors: []string{
				"<operating_system>linux</operating_system>",
				"<linux_distribution>Fedora 41</linux_distribution>",
				"<shell>zsh</shell>",
				"<preferred_language>French</preferred_language>",
				"Use judgement when deciding between suggesting a command",
				"## Available Skills",
				"  - deploy: Deploy the app &lt;safely&gt;",
				"  - review: Code review &amp; checks",
				"\n  Note: 2 more skills; use `load_skill`.",
				`  <user_context path="/home/user/.config/atuin/TERMINAL.md">Always use ` + "`rg`" + ` &amp; prefer &lt;tabs&gt;.</user_context>`,
				"The user may interact with the same conversation across multiple TUI sessions",
				customSafetyPrompt,
			},
		},
		{
			name:    "default_no_execute",
			context: EmptyContext(),
			config:  config.Default(),
			host:    Host{},
			anchors: []string{
				"Since you don't have access to tools that can run commands directly, always use suggest_command",
			},
			absent: []string{"The user prefers command suggestions", "Use judgement when deciding"},
		},
		{
			name:    "default_run",
			context: EmptyContext(),
			config:  withPreference(config.Run),
			host:    Host{},
			anchors: []string{
				"The user prefers that you run commands directly with execute_shell_command",
			},
		},
		{
			name:    "default_suggest",
			context: EmptyContext(),
			config:  withPreference(config.Suggest),
			host:    Host{},
			anchors: []string{
				"The user prefers command suggestions over direct execution.",
			},
		},
		{
			name:    "default_skills_no_overflow",
			context: EmptyContext(),
			config:  withOneSkill(),
			host:    Host{},
			anchors: []string{
				"## Available Skills",
				"  - deploy: Deploy the app",
			},
			absent: []string{"\n  Note: "},
		},
		{
			name:    "default_dev_mode",
			context: EmptyContext(),
			config:  config.Default(),
			host:    Host{DevMode: true},
			anchors: []string{
				"NOTE: You are in development mode.",
				"You are Atuin's AI assistant",
			},
		},
		{
			name:    "default_version_18_16_2",
			context: EmptyContext(),
			config:  withVersion(config.Default(), "18.16.2"),
			host:    Host{},
			anchors: []string{"You are Atuin's AI assistant"},
			absent:  []string{"## Output Capture (pty-proxy)", "# New Capabilities"},
		},
		{
			name:    "default_version_18_17_0",
			context: EmptyContext(),
			config:  withVersion(config.Default(), "18.17.0"),
			host:    Host{},
			anchors: []string{
				"## Output Capture (pty-proxy)",
				"eval \"$(atuin pty-proxy init zsh)\"",
			},
			absent: []string{"# New Capabilities"},
		},
		{
			name:    "default_version_19_0_1",
			context: EmptyContext(),
			config:  withVersion(config.Default(), "19.0.1"),
			host:    Host{},
			anchors: []string{
				"## Output Capture (pty-proxy)",
			},
			absent: []string{"# New Capabilities"},
		},
		{
			name:    "default_version_banana",
			context: EmptyContext(),
			config:  withVersion(config.Default(), "banana"),
			host:    Host{},
			anchors: []string{"You are Atuin's AI assistant"},
			absent:  []string{"## Output Capture (pty-proxy)", "# New Capabilities"},
		},
		{
			name:    "default_version_18_15_0_beta",
			context: EmptyContext(),
			config:  withVersion(config.Default(), "18.15.0-beta"),
			host:    Host{},
			anchors: []string{
				"# New Capabilities",
				"The user is running Atuin v18.15.0-beta",
				"- v18.15.0",
				"- v18.16.0",
			},
			absent: []string{"- v18.14.0", "## Output Capture (pty-proxy)"},
		},
		{
			name:    "concise_empty",
			context: EmptyContext(),
			config:  concise(),
			host:    Host{},
			anchors: []string{
				"You are Atuin's AI shell assistant. Help users with shell commands.",
				"## Response Guidelines",
				"## Safety",
				"Every request includes a <turn_context> block (current UTC date",
				"# New Capabilities",
			},
			absent: []string{"## Dangerous Commands", "## Tool Usage\n\nYou may make multiple turns"},
		},
		{
			name:    "concise_full",
			context: fullContext(),
			config:  conciseFull(),
			host:    Host{SafetyPrompt: customSafetyPrompt},
			anchors: []string{
				"<operating_system>linux</operating_system>",
				"<linux_distribution>Fedora 41</linux_distribution>",
				"<shell>zsh</shell>",
				"<preferred_language>French</preferred_language>",
				"Use judgement when deciding between suggesting a command",
				"## Available Skills",
				"  - deploy: Deploy the app &lt;safely&gt;",
				"\n  Note: 2 more skills; use `load_skill`.",
				`  <user_context path="/home/user/.config/atuin/TERMINAL.md">`,
				customSafetyPrompt,
			},
		},
		{
			name:    "concise_no_execute",
			context: EmptyContext(),
			config:  concise(),
			host:    Host{},
			anchors: []string{
				"Since you don't have access to tools that can run commands directly",
			},
		},
		{
			name:    "concise_run",
			context: EmptyContext(),
			config: func() config.Config {
				cfg := concise()
				cfg.Capabilities = capabilities.FromList([]string{"client_v1_execute_shell_command"})
				cfg.RunPreference = config.Run
				return cfg
			}(),
			host: Host{},
			anchors: []string{
				"The user prefers that you run commands directly with execute_shell_command",
			},
		},
		{
			name:    "concise_suggest",
			context: EmptyContext(),
			config: func() config.Config {
				cfg := concise()
				cfg.Capabilities = capabilities.FromList([]string{"client_v1_execute_shell_command"})
				cfg.RunPreference = config.Suggest
				return cfg
			}(),
			host: Host{},
			anchors: []string{
				"The user prefers command suggestions over direct execution.",
			},
		},
		{
			name:    "concise_skills_no_overflow",
			context: EmptyContext(),
			config: func() config.Config {
				cfg := concise()
				cfg.Capabilities = capabilities.FromList([]string{"client_v1_load_skill"})
				cfg.Skills = []config.SkillSummary{{Name: "deploy", Description: "Deploy the app"}}
				return cfg
			}(),
			host: Host{},
			anchors: []string{
				"## Available Skills",
				"  - deploy: Deploy the app",
			},
			absent: []string{"\n  Note: "},
		},
		{
			name:    "concise_dev_mode",
			context: EmptyContext(),
			config:  concise(),
			host:    Host{DevMode: true},
			anchors: []string{
				"NOTE: You are in development mode.",
				"You are Atuin's AI shell assistant.",
			},
		},
		{
			name:    "concise_version_18_16_2",
			context: EmptyContext(),
			config:  withVersion(concise(), "18.16.2"),
			host:    Host{},
			anchors: []string{"You are Atuin's AI shell assistant."},
			absent:  []string{"## Output Capture (pty-proxy)", "# New Capabilities"},
		},
		{
			name:    "concise_version_18_17_0",
			context: EmptyContext(),
			config:  withVersion(concise(), "18.17.0"),
			host:    Host{},
			anchors: []string{
				"## Output Capture (pty-proxy)",
			},
			absent: []string{"# New Capabilities"},
		},
	}
}

func TestGoldenMatrix(t *testing.T) {
	for _, scenario := range goldenScenarios() {
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(goldenDir, scenario.name+".txt")
			goldenBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v", path, err)
			}
			golden := string(goldenBytes)
			if golden == "" {
				t.Fatalf("golden %s is empty", path)
			}

			got := Select(scenario.context, scenario.config, scenario.host)
			if got != golden {
				t.Fatalf("prompt does not match golden %s\nfirst diff: %s",
					scenario.name, firstDiff(got, golden))
			}

			// Anchor containment (blueprint 3.6): a blank or truncated golden
			// must not be able to pass. Assert against the golden text itself,
			// not just the builder output.
			for _, anchor := range scenario.anchors {
				if !strings.Contains(golden, anchor) {
					t.Errorf("golden %s is missing anchor %q", scenario.name, anchor)
				}
				if !strings.Contains(got, anchor) {
					t.Errorf("built prompt is missing anchor %q", anchor)
				}
			}
			for _, absent := range scenario.absent {
				if strings.Contains(golden, absent) {
					t.Errorf("golden %s unexpectedly contains %q", scenario.name, absent)
				}
				if strings.Contains(got, absent) {
					t.Errorf("built prompt unexpectedly contains %q", absent)
				}
			}
		})
	}
}

// firstDiff reports the first differing rune position with a short window
// around it, which is far more useful than two multi-kilobyte blobs.
func firstDiff(got, want string) string {
	gotRunes := []rune(got)
	wantRunes := []rune(want)
	limit := len(gotRunes)
	if len(wantRunes) < limit {
		limit = len(wantRunes)
	}
	index := 0
	for index < limit && gotRunes[index] == wantRunes[index] {
		index++
	}
	if index == limit && len(gotRunes) == len(wantRunes) {
		return "none"
	}
	start := index - 20
	if start < 0 {
		start = 0
	}
	window := func(runes []rune) string {
		end := index + 40
		if end > len(runes) {
			end = len(runes)
		}
		return string(runes[start:end])
	}
	return "at rune " + strconv.Itoa(index) + "\n got: " + fmt.Sprintf("%q", window(gotRunes)) +
		"\nwant: " + fmt.Sprintf("%q", window(wantRunes))
}

func TestTurnContextExact(t *testing.T) {
	got := TurnContext(EmptyContext(), "July 10, 2026")
	want := "<turn_context>\n  <current_date_utc>July 10, 2026</current_date_utc>\n</turn_context>"
	if got != want {
		t.Fatalf("TurnContext mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestTurnContextTruncation(t *testing.T) {
	sixty := strings.Repeat("a", 60)
	got := TurnContext(Context{PWD: strPtr(sixty + "b")}, "d")
	if !strings.Contains(got, "<current_directory>"+sixty+"...</current_directory>") {
		t.Errorf("61-rune pwd was not truncated to 60 runes + ...: %q", got)
	}

	exactly300 := strings.Repeat("x", 300)
	got = TurnContext(Context{LastCommand: strPtr(exactly300)}, "d")
	if !strings.Contains(got, "<last_command>"+exactly300+"</last_command>") {
		t.Error("300-rune last_command should pass through unchanged")
	}

	got = TurnContext(Context{LastCommand: strPtr(exactly300 + "y")}, "d")
	if !strings.Contains(got, "<last_command>"+exactly300+"...</last_command>") {
		t.Error("301-rune last_command should truncate to 300 runes + ...")
	}
}

func TestTurnContextCountsGraphemesNotRunes(t *testing.T) {
	// 61 'é' codepoints = 122 UTF-8 bytes. Grapheme-based truncation keeps 60
	// clusters; a byte-based implementation would produce a mangled prefix.
	value := strings.Repeat("é", 61)
	got := TurnContext(Context{PWD: strPtr(value)}, "d")
	if !strings.Contains(got, "<current_directory>"+strings.Repeat("é", 60)+"...</current_directory>") {
		t.Errorf("pwd truncation did not count graphemes: %q", got)
	}
	if strings.Contains(got, strings.Repeat("é", 61)) {
		t.Error("61-cluster value should have been truncated")
	}

	// Decomposed é is two runes but one grapheme. 61 of them are 61 clusters
	// and 122 runes; rune counting would keep only 30 clusters.
	decomposed := strings.Repeat("e\u0301", 61)
	got = TurnContext(Context{PWD: strPtr(decomposed)}, "d")
	want := strings.Repeat("e\u0301", 60) + "..."
	if !strings.Contains(got, "<current_directory>"+want+"</current_directory>") {
		t.Errorf("pwd truncation did not keep 60 decomposed clusters: %q", got)
	}

	// The same rule applies to last_command's 300-cluster cap.
	exactly300 := strings.Repeat("e\u0301", 300)
	got = TurnContext(Context{LastCommand: strPtr(exactly300)}, "d")
	if !strings.Contains(got, "<last_command>"+exactly300+"</last_command>") {
		t.Error("300-cluster decomposed last_command should pass unchanged")
	}
	got = TurnContext(Context{LastCommand: strPtr(exactly300 + "e\u0301")}, "d")
	if !strings.Contains(got, "<last_command>"+exactly300+"...</last_command>") {
		t.Error("301-cluster last_command should truncate to 300 clusters + ...")
	}
}

func TestTurnContextTruncatesZWJEmojiOnGraphemeBoundary(t *testing.T) {
	// 59 ASCII + one seven-rune ZWJ family + one ASCII = 61 graphemes. The cut
	// at 60 must keep the whole family and must not split it into replacement
	// characters.
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	input := strings.Repeat("a", 59) + family + "b"
	got := TurnContext(Context{PWD: strPtr(input)}, "d")
	want := strings.Repeat("a", 59) + family + "..."
	if !strings.Contains(got, "<current_directory>"+want+"</current_directory>") {
		t.Errorf("pwd truncation split a ZWJ family: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Error("pwd truncation produced invalid UTF-8")
	}
}

func TestBuildContextDescriptionEmpty(t *testing.T) {
	if got := BuildContextDescription(EmptyContext()); got != "" {
		t.Errorf("empty context should produce no description, got %q", got)
	}
}

func TestBuildContextDescriptionOrderAndEscaping(t *testing.T) {
	context := Context{
		OS:                strPtr("a<b"),
		Distro:            strPtr("d&d"),
		Shell:             strPtr(""),
		PreferredLanguage: strPtr("fr"),
	}
	got := BuildContextDescription(context)
	want := contextPreamble +
		"<user_environment>\n" +
		"  <operating_system>a&lt;b</operating_system>\n" +
		"  <linux_distribution>d&amp;d</linux_distribution>\n" +
		"  <shell></shell>\n" +
		"  <preferred_language>fr</preferred_language>\n" +
		"</user_environment>"
	if got != want {
		t.Fatalf("context description mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestBuildContextDescriptionTruncatesByGraphemes(t *testing.T) {
	value := strings.Repeat("z", 31)
	got := BuildContextDescription(Context{OS: strPtr(value)})
	if !strings.Contains(got, "<operating_system>"+strings.Repeat("z", 30)+"...</operating_system>") {
		t.Errorf("os truncation mismatch: %q", got)
	}

	// Decomposed é: 31 clusters = 62 runes. The shell cap is 20 grapheme
	// clusters, so truncation must keep 20 whole clusters, not 20 runes (10
	// clusters).
	decomposed := strings.Repeat("e\u0301", 31)
	got = BuildContextDescription(Context{Shell: strPtr(decomposed)})
	want := "<shell>" + strings.Repeat("e\u0301", 20) + "...</shell>"
	if !strings.Contains(got, want) {
		t.Errorf("shell truncation did not keep 20 decomposed clusters: %q", got)
	}

	// Flags are one grapheme made of two runes: the preferred_language cap is
	// 50, so 51 flags truncate to 50 whole flags.
	flag := "\U0001F1FA\U0001F1F8"
	got = BuildContextDescription(Context{PreferredLanguage: strPtr(strings.Repeat(flag, 51))})
	want = "<preferred_language>" + strings.Repeat(flag, 50) + "...</preferred_language>"
	if !strings.Contains(got, want) {
		t.Errorf("preferred_language truncation split a flag: %q", got)
	}
}

func TestXMLEscape(t *testing.T) {
	if got, want := XMLEscape("a & b < c > d"), "a &amp; b &lt; c &gt; d"; got != want {
		t.Errorf("XMLEscape = %q, want %q", got, want)
	}
	if got, want := XMLEscape("<&>"), "&lt;&amp;&gt;"; got != want {
		t.Errorf("XMLEscape order = %q, want %q", got, want)
	}
	// A raw ampersand is escaped once, producing "&amp;", not "&amp;amp;".
	if got, want := XMLEscape("AT&T"), "AT&amp;T"; got != want {
		t.Errorf("XMLEscape(%q) = %q, want %q", "AT&T", got, want)
	}
}

func TestPreferredLanguageCallout(t *testing.T) {
	if got := maybeCallOutPreferredLanguage(Context{PreferredLanguage: strPtr("")}); got != "" {
		t.Errorf("empty preferred language should not emit the callout, got %q", got)
	}
	if got := maybeCallOutPreferredLanguage(EmptyContext()); got != "" {
		t.Errorf("absent preferred language should not emit the callout, got %q", got)
	}
	if got := maybeCallOutPreferredLanguage(Context{PreferredLanguage: strPtr("fr")}); got != preferredLanguageCallout {
		t.Errorf("present preferred language should emit the callout, got %q", got)
	}
}

func TestXMLEscapeAttribute(t *testing.T) {
	if got, want := XMLEscapeAttribute(`/a"b'c<&>`), "/a&quot;b&apos;c&lt;&amp;&gt;"; got != want {
		t.Errorf("XMLEscapeAttribute = %q, want %q", got, want)
	}
}

func TestUserContextAttributeEscaping(t *testing.T) {
	cfg := config.Default()
	cfg.UserContexts = []config.UserContext{{
		FilePath: `/home/a"b'c<&>.md`,
		Content:  "x < y & z > w",
	}}
	got := maybeUserContexts(cfg)
	if !strings.Contains(got, `path="/home/a&quot;b&apos;c&lt;&amp;&gt;.md"`) {
		t.Errorf("user_context path was not attribute-escaped: %q", got)
	}
	if !strings.Contains(got, "x &lt; y &amp; z &gt; w") {
		t.Errorf("user_context content was not escaped: %q", got)
	}
}

func TestCollapseBlankRuns(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"four_to_two", "a\n\n\n\nb", "a\n\nb"},
		{"six_to_four", "a\n\n\n\n\n\nb", "a\n\n\n\nb"},
		{"eight_to_four", "a\n\n\n\n\n\n\n\nb", "a\n\n\n\nb"},
		{"two_untouched", "a\n\nb", "a\n\nb"},
		{"three_untouched", "a\n\n\nb", "a\n\n\nb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := collapseBlankRuns(tc.in); got != tc.want {
				t.Errorf("collapseBlankRuns(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSelectVariants(t *testing.T) {
	context := EmptyContext()
	host := Host{}
	base := config.Default()

	for _, value := range []*string{nil, strPtr("default"), strPtr("bogus")} {
		cfg := base
		cfg.PromptFn = value
		if got, want := Select(context, cfg, host), BuildSystemPrompt(context, cfg, host); got != want {
			t.Errorf("PromptFn %v should select the default builder", value)
		}
	}

	conciseCfg := base
	conciseCfg.PromptFn = strPtr("concise")
	if got, want := Select(context, conciseCfg, host), BuildConcisePrompt(context, conciseCfg, host); got != want {
		t.Error("PromptFn concise should select the concise builder")
	}
	if Select(context, conciseCfg, host) == BuildSystemPrompt(context, conciseCfg, host) {
		t.Error("concise selection produced the default prompt")
	}
}

func TestAssembleSystemPrompt(t *testing.T) {
	cases := []struct {
		name     string
		base     string
		sections []string
		extra    *string
		want     string
	}{
		{"base_only", "base", nil, nil, "base"},
		{"sections", "base", []string{"one", "two"}, nil, "base\n\none\n\ntwo"},
		{"extra", "base", nil, strPtr("guide"), "base\n\nguide"},
		{"empty_extra_is_appended", "base", nil, strPtr(""), "base\n\n"},
		{"sections_and_extra", "base", []string{"one"}, strPtr("guide"), "base\n\none\n\nguide"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AssembleSystemPrompt(tc.base, tc.sections, tc.extra); got != tc.want {
				t.Errorf("AssembleSystemPrompt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSuggestVsRunBranches(t *testing.T) {
	noExec := config.Default()
	if got := maybeSuggestVsRun(noExec); got != noExecuteGuidance {
		t.Errorf("no execute capability: got %q", got)
	}

	for _, tc := range []struct {
		pref config.RunPreference
		want string
	}{
		{config.Auto, autoPreferenceGuidance},
		{config.Suggest, suggestPreferenceGuidance},
		{config.Run, runPreferenceGuidance},
	} {
		cfg := config.Default()
		cfg.Capabilities = capabilities.FromList([]string{"client_v1_execute_shell_command"})
		cfg.RunPreference = tc.pref
		if got := maybeSuggestVsRun(cfg); got != tc.want {
			t.Errorf("run preference %v: got %q", tc.pref, got)
		}
	}
}

// promptForVersion mirrors the prompt_test.gleam helper of the same name.
func promptForVersion(version *string) string {
	cfg := config.Default()
	cfg.AppVersion = version
	return BuildSystemPrompt(EmptyContext(), cfg, Host{DevMode: false, SafetyPrompt: ""})
}

// Mirrors pty_proxy_included_at_supporting_version_test.
func TestPtyProxyIncludedAtSupportingVersion(t *testing.T) {
	if !strings.Contains(promptForVersion(strPtr("18.17.0")), "atuin pty-proxy") {
		t.Error("18.17.0 should include the pty-proxy guidance")
	}
	if !strings.Contains(promptForVersion(strPtr("19.0.1")), "atuin pty-proxy") {
		t.Error("19.0.1 should include the pty-proxy guidance")
	}
}

// Mirrors pty_proxy_omitted_below_supporting_version_test.
func TestPtyProxyOmittedBelowSupportingVersion(t *testing.T) {
	if strings.Contains(promptForVersion(strPtr("18.16.2")), "pty-proxy") {
		t.Error("18.16.2 should not include the pty-proxy guidance")
	}
}

// Mirrors pty_proxy_omitted_for_unknown_or_invalid_version_test.
func TestPtyProxyOmittedForUnknownOrInvalidVersion(t *testing.T) {
	if strings.Contains(promptForVersion(nil), "pty-proxy") {
		t.Error("unknown version should not include the pty-proxy guidance")
	}
	if strings.Contains(promptForVersion(strPtr("banana")), "pty-proxy") {
		t.Error("invalid version should not include the pty-proxy guidance")
	}
}

// TestNoFixtureSystemPromptOracle pins the planning-time negative finding
// (review item 15): the vendored OpenRouter captures contain no system prompt,
// so the hand-transcribed goldens remain the only prompt-bytes oracle. The
// test skips while the fixture directory does not exist yet (P0-17 owns it)
// and fails if a future capture introduces a system message that someone might
// mistake for an independent oracle without updating P0-11.
func TestNoFixtureSystemPromptOracle(t *testing.T) {
	dir := "../../../testdata/openrouter"
	if _, err := os.ReadDir(dir); err != nil {
		if os.IsNotExist(err) {
			t.Skip("testdata/openrouter is not vendored yet; goldens remain the only prompt oracle")
		}
		t.Fatalf("read %s: %v", dir, err)
	}

	systemMarkers := []string{`"role":"system"`, `"role": "system"`}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(body)
		for _, marker := range systemMarkers {
			if strings.Contains(text, marker) {
				t.Errorf("%s contains %s; fixtures must not be treated as a prompt oracle without revisiting P0-11", path, marker)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

// assertAnchorOrder proves each anchor is present and appears in the given
// order, which is the assembly order transcribed in P0-11. It does not replace
// the goldens; it catches a combination-specific ordering bug that the sampled
// golden matrix (review L2) does not materialize.
func assertAnchorOrder(t *testing.T, text string, anchors []string) {
	t.Helper()
	previous := -1
	for _, anchor := range anchors {
		index := strings.Index(text, anchor)
		if index < 0 {
			t.Fatalf("prompt is missing anchor %q", anchor)
		}
		if index <= previous {
			t.Fatalf("anchor %q is out of order (at %d, previous %d)", anchor, index, previous)
		}
		previous = index
	}
}

// P0-11's golden matrix samples each axis plus one combined cell per variant
// (review L2). These two combinations add the cross-axis order assertion the
// sample does not cover: dev mode + all capabilities + version +
// invocations + user contexts + skills + host safety, and the concise
// equivalent.
func TestSectionAssemblyOrderAcrossCombinations(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		cfg := config.Default()
		cfg.Capabilities = capabilities.FromList(allClientCapabilities())
		cfg.Skills = fullSkills()
		cfg.SkillsOverflow = strPtr("2 more skills; use `load_skill`.")
		cfg.UserContexts = fullUserContexts()
		cfg.AppVersion = strPtr("18.17.0")

		got := Select(fullContext(), cfg, Host{DevMode: true, SafetyPrompt: customSafetyPrompt})
		assertAnchorOrder(t, got, []string{
			"NOTE: You are in development mode.",
			"You are Atuin's AI assistant, built into the Atuin shell plugin.",
			"Use judgement when deciding between suggesting a command",
			"## Dangerous Commands",
			"<user_environment>",
			preferredLanguageCallout,
			"Every request includes a <turn_context> block",
			"## Output Capture (pty-proxy)",
			invocationsSection,
			"<user_contexts>",
			"## Available Skills",
			customSafetyPrompt,
		})
	})

	t.Run("concise", func(t *testing.T) {
		cfg := config.Default()
		cfg.PromptFn = strPtr("concise")
		cfg.Capabilities = capabilities.FromList(allClientCapabilities())
		cfg.Skills = fullSkills()
		cfg.UserContexts = fullUserContexts()
		cfg.AppVersion = strPtr("18.17.0")

		got := Select(fullContext(), cfg, Host{DevMode: true, SafetyPrompt: customSafetyPrompt})
		assertAnchorOrder(t, got, []string{
			"NOTE: You are in development mode.",
			"You are Atuin's AI shell assistant.",
			"Use judgement when deciding between suggesting a command",
			"## Safety",
			"<user_environment>",
			preferredLanguageCallout,
			"Every request includes a <turn_context> block (current UTC date",
			"## Output Capture (pty-proxy)",
			"<user_contexts>",
			"## Available Skills",
			customSafetyPrompt,
		})
	})
}
