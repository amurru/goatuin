package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// --- frontmatter ---

func TestParseFrontmatter(t *testing.T) {
	cases := map[string]struct {
		content  string
		name     *string
		desc     *string
		disable  bool
		bodyTrim string // "" means don't check
	}{
		"basic": {
			"---\nname: my-skill\ndescription: A test skill\ndisable-model-invocation: true\n---\n\nBody content here.\n",
			strPtr("my-skill"), strPtr("A test skill"), true, "Body content here.",
		},
		"no frontmatter": {
			"Just a body with no frontmatter.", nil, nil, false, "Just a body with no frontmatter.",
		},
		"empty": {
			"---\n---\n\nBody after empty frontmatter.\n", nil, nil, false, "Body after empty frontmatter.",
		},
		"missing fields": {"---\nname: partial\n---\n\nSome body.\n", strPtr("partial"), nil, false, ""},
		"unknown fields": {"---\nname: my-skill\nfuture-field: some value\nanother: 42\n---\n\nBody.\n", strPtr("my-skill"), nil, false, ""},
		"crlf":           {"---\r\nname: my-skill\r\ndescription: A test skill\r\n---\r\n\r\nBody content here.\r\n", strPtr("my-skill"), strPtr("A test skill"), false, "Body content here."},
		"crlf multibyte": {"---\r\nname: cafe\r\ndisable-model-invocation: true\r\ndescription: Orders a café\r\n---\r\n\r\nBody content here.\r\n", strPtr("cafe"), strPtr("Orders a café"), true, "Body content here."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed := Parse(tc.content)
			checkPtr(t, "name", parsed.Frontmatter.Name, tc.name)
			checkPtr(t, "description", parsed.Frontmatter.Description, tc.desc)
			if parsed.Frontmatter.DisableModelInvocation != tc.disable {
				t.Fatalf("disable = %v, want %v", parsed.Frontmatter.DisableModelInvocation, tc.disable)
			}
			if tc.bodyTrim != "" && strings.TrimSpace(parsed.Body) != tc.bodyTrim {
				t.Fatalf("body = %q, want %q", parsed.Body, tc.bodyTrim)
			}
		})
	}
}

func TestMultilineFoldedDescription(t *testing.T) {
	content := "---\nname: release\ndescription: >\n  Orchestrate a multi-step release - version bumping,\n  changelog generation.\ndisable-model-invocation: true\n---\n\n# Release steps\n"
	parsed := Parse(content)
	if parsed.Frontmatter.Name == nil || *parsed.Frontmatter.Name != "release" {
		t.Fatalf("name = %v", parsed.Frontmatter.Name)
	}
	desc := *parsed.Frontmatter.Description
	if !strings.Contains(desc, "Orchestrate a multi-step release") || !strings.Contains(desc, "changelog generation") {
		t.Fatalf("description = %q", desc)
	}
	if !parsed.Frontmatter.DisableModelInvocation || !strings.Contains(parsed.Body, "# Release steps") {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestBodyWithTripleDashes(t *testing.T) {
	content := "---\nname: test\n---\n\nSome body.\n\n---\n\nMore body after a horizontal rule.\n"
	parsed := Parse(content)
	if parsed.Frontmatter.Name == nil || *parsed.Frontmatter.Name != "test" {
		t.Fatalf("name = %v", parsed.Frontmatter.Name)
	}
	if !strings.Contains(parsed.Body, "Some body.") || !strings.Contains(parsed.Body, "More body after a horizontal rule.") {
		t.Fatalf("body = %q", parsed.Body)
	}
}

func checkPtr(t *testing.T, label string, got, want *string) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	if got != nil && *got != *want {
		t.Fatalf("%s = %q, want %q", label, *got, *want)
	}
}

func strPtr(value string) *string { return &value }

// --- walker ---

func setupSkill(t *testing.T, dir, relPath, content string) {
	t.Helper()
	skillDir := filepath.Join(dir, relPath)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, SkillFilename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverFiles(t *testing.T) {
	t.Run("project skills", func(t *testing.T) {
		dir := t.TempDir()
		skillsDir := filepath.Join(dir, "skills")
		setupSkill(t, skillsDir, "deploy", "---\nname: deploy\n---\nDeploy.")
		files := DiscoverFiles(skillsDir, "/nonexistent")
		if len(files) != 1 || files[0].DirName != "deploy" || !files[0].IsProject {
			t.Fatalf("files = %+v", files)
		}
	})

	t.Run("global skills", func(t *testing.T) {
		dir := t.TempDir()
		skillsDir := filepath.Join(dir, "skills")
		setupSkill(t, skillsDir, "review", "---\nname: review\n---\nReview.")
		files := DiscoverFiles("", skillsDir)
		if len(files) != 1 || files[0].DirName != "review" || files[0].IsProject {
			t.Fatalf("files = %+v", files)
		}
	})

	t.Run("nested skills", func(t *testing.T) {
		dir := t.TempDir()
		skillsDir := filepath.Join(dir, "skills")
		setupSkill(t, skillsDir, "ops/deploy", "---\nname: deploy\n---\n")
		setupSkill(t, skillsDir, "ops/rollback", "---\nname: rollback\n---\n")
		if files := DiscoverFiles(skillsDir, "/nonexistent"); len(files) != 2 {
			t.Fatalf("files = %d", len(files))
		}
	})

	t.Run("project before global", func(t *testing.T) {
		projectSkills := filepath.Join(t.TempDir(), "skills")
		globalSkills := filepath.Join(t.TempDir(), "skills")
		setupSkill(t, projectSkills, "a-skill", "project")
		setupSkill(t, globalSkills, "b-skill", "global")
		files := DiscoverFiles(projectSkills, globalSkills)
		if len(files) != 2 || !files[0].IsProject || files[1].IsProject {
			t.Fatalf("files = %+v", files)
		}
	})

	t.Run("missing directories", func(t *testing.T) {
		if files := DiscoverFiles("/does/not/exist", "/also/missing"); len(files) != 0 {
			t.Fatalf("files = %+v", files)
		}
	})

	t.Run("the global dir is not also a project dir", func(t *testing.T) {
		home := t.TempDir()
		project := filepath.Join(home, ".atuin", "skills")
		elsewhere := filepath.Join(home, "elsewhere", "skills")
		for _, dir := range []string{project, elsewhere} {
			setupSkill(t, dir, "deploy", "---\nname: deploy\n---\nDeploy.")
		}
		cases := map[string]struct {
			global       string
			wantCount    int
			firstProject bool
		}{
			"global":  {project, 1, false},
			"project": {elsewhere, 2, true},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				files := DiscoverFiles(project, tc.global)
				if len(files) != tc.wantCount || files[0].IsProject != tc.firstProject {
					t.Fatalf("files = %+v", files)
				}
			})
		}
	})
}

// --- interpolate ---

func commandBodies(commands []Command) []string {
	bodies := make([]string, len(commands))
	for i, command := range commands {
		bodies[i] = command.Body
	}
	return bodies
}

func TestParseCommands(t *testing.T) {
	cases := map[string]struct {
		source string
		bodies []string
	}{
		"double backtick": {"Host: !``echo `hostname` ``", []string{"echo `hostname` "}},
		"block": {
			"Before\n\n```!\necho hello\npython3 --version\n```\n\nAfter",
			[]string{"echo hello\npython3 --version"},
		},
		"regular ignored":   {"Normal `code span` and ```bash\necho hi\n```", nil},
		"bang not adjacent": {"Exclaim! Then `code` here.", nil},
		"mixed": {
			"# Project Context\n\nBranch: !`git branch --show-current`\n\nRegular code: `not a command`\n\n```!\necho $VIRTUAL_ENV\n```\n\n```bash\necho not interpolated\n```\n\nEnd.",
			[]string{"git branch --show-current", "echo $VIRTUAL_ENV"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := commandBodies(ParseCommands(tc.source))
			if len(got) != len(tc.bodies) {
				t.Fatalf("bodies = %v, want %v", got, tc.bodies)
			}
			for i := range got {
				if got[i] != tc.bodies[i] {
					t.Fatalf("bodies = %v, want %v", got, tc.bodies)
				}
			}
		})
	}
}

func TestParseInlineCommandRange(t *testing.T) {
	source := "Branch: !`git branch --show-current`"
	commands := ParseCommands(source)
	if len(commands) != 1 || commands[0].Body != "git branch --show-current" {
		t.Fatalf("commands = %+v", commands)
	}
	if source[commands[0].Start:commands[0].End] != "!`git branch --show-current`" {
		t.Fatalf("range = %q", source[commands[0].Start:commands[0].End])
	}
}

// fakeRunner records commands and returns a marker. Interpolate runs the
// commands in parallel, so the recording is mutex-guarded.
func fakeRunner(seen *[]string) Runner {
	var mutex sync.Mutex
	return func(_ context.Context, _, command string) string {
		mutex.Lock()
		*seen = append(*seen, command)
		mutex.Unlock()
		return "<" + command + ">"
	}
}

func TestInterpolate(t *testing.T) {
	cases := map[string]struct {
		source string
		want   string
	}{
		"inline":          {"Branch: !`main`", "Branch: <main>"},
		"block":           {"Before\n\n```!\nhello\n```\n\nAfter", "Before\n\n<hello>\n\nAfter"},
		"preserves plain": {"Just plain markdown with `code` and no bangs.", "Just plain markdown with `code` and no bangs."},
		"multiple":        {"A: !`one` B: !`two`", "A: <one> B: <two>"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var seen []string
			if got := Interpolate(context.Background(), tc.source, "sh", fakeRunner(&seen)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// --- registry ---

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{"My Skill": "my-skill", "deploy_prod": "deploy-prod", "code-review": "code-review"}
	for input, want := range cases {
		if got := sanitizeName(input); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFirstParagraph(t *testing.T) {
	cases := map[string]*string{
		"Hello world\nSecond line\n\nNew paragraph": strPtr("Hello world Second line"),
		"":            nil,
		"\n\n":        nil,
		"Single line": strPtr("Single line"),
	}
	for input, want := range cases {
		got, ok := firstParagraph(input)
		if (want == nil) != !ok {
			t.Fatalf("firstParagraph(%q) = %q, %v", input, got, ok)
		}
		if want != nil && got != *want {
			t.Fatalf("firstParagraph(%q) = %q, want %q", input, got, *want)
		}
	}
}

func TestSubstituteArguments(t *testing.T) {
	cases := map[string]struct {
		body, args, want string
	}{
		"replaces":               {"Deploy $ARGUMENTS to production.", "patch", "Deploy patch to production."},
		"multiple":               {"Run $ARGUMENTS then verify $ARGUMENTS worked.", "migrate", "Run migrate then verify migrate worked."},
		"appends":                {"Do the thing.", "extra context", "Do the thing.\n\nARGUMENTS: extra context"},
		"no args no placeholder": {"Just a body.", "", "Just a body."},
		"no args clears":         {"Deploy $ARGUMENTS to production.", "", "Deploy  to production."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := SubstituteArguments(tc.body, tc.args); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func descriptor(name, description string, disabled bool) Descriptor {
	return Descriptor{Name: name, Description: description, SourcePath: name + "/SKILL.md", DisableModelInvocation: disabled}
}

func TestServerSkillsBudget(t *testing.T) {
	registry := &Registry{skills: []Descriptor{
		descriptor("a", "Short desc", false),
		descriptor("b", "Another desc", false),
	}}
	summaries, overflow := registry.ServerSkillsWithBudget(4096)
	if len(summaries) != 2 || overflow != "" {
		t.Fatalf("summaries = %v, overflow = %q", summaries, overflow)
	}

	long := &Registry{skills: []Descriptor{
		descriptor("first", strings.Repeat("x", 200), false),
		descriptor("second", strings.Repeat("y", 200), false),
	}}
	summaries, overflow = long.ServerSkillsWithBudget(260)
	if len(summaries) != 1 || summaries[0].Name != "first" {
		t.Fatalf("summaries = %v", summaries)
	}
	if !strings.Contains(overflow, "second") || !strings.Contains(overflow, "1 additional") {
		t.Fatalf("overflow = %q", overflow)
	}
}

func TestServerSkillsExcludesDisabled(t *testing.T) {
	registry := &Registry{skills: []Descriptor{
		descriptor("visible", "I show up", false),
		descriptor("hidden", "I don't", true),
	}}
	summaries, _ := registry.ServerSkills()
	if len(summaries) != 1 || summaries[0].Name != "visible" {
		t.Fatalf("summaries = %v", summaries)
	}
	if len(registry.All()) != 2 {
		t.Fatalf("all = %v", registry.All())
	}
}

func TestEndToEndDiscover(t *testing.T) {
	skillsDir := filepath.Join(t.TempDir(), "skills")
	setupSkill(t, skillsDir, "my-skill", "---\nname: my-skill\ndescription: A test skill\n---\n\nBody here.\n")
	setupSkill(t, skillsDir, "release", "---\nname: release\ndescription: >\n  Multi-line\n  description here.\n---\n\nRelease steps.\n")

	registry := DiscoverFromDirs(skillsDir, "/nonexistent")
	if len(registry.All()) != 2 {
		t.Fatalf("skills = %v", registry.All())
	}
	mySkill, ok := registry.Get("my-skill")
	if !ok || mySkill.Description != "A test skill" {
		t.Fatalf("my-skill = %+v", mySkill)
	}
	release, ok := registry.Get("release")
	if !ok || !strings.Contains(release.Description, "Multi-line") {
		t.Fatalf("release = %+v", release)
	}
}

func TestRunsCommands(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		body string
		want bool
	}{
		"text only":      {"Deploy with `make deploy`.", false},
		"inline command": {"Branch: !`git branch --show-current`", true},
		"block command":  {"Status:\n\n```!\ngit status\n```\n", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sourcePath := filepath.Join(dir, name+".md")
			if err := os.WriteFile(sourcePath, []byte("---\nname: deploy\n---\n"+tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			registry := &Registry{skills: []Descriptor{{Name: "deploy", SourcePath: sourcePath}}}
			if got := registry.RunsCommands("deploy"); got != tc.want {
				t.Fatalf("RunsCommands = %v, want %v", got, tc.want)
			}
		})
	}
	if (&Registry{}).RunsCommands("missing") {
		t.Fatal("unknown skill runs commands")
	}
}
