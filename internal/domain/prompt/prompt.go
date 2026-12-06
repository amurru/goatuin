// Package prompt ports Atuin AI core's domain/prompt.gleam: the system prompt
// builder for the unified chat endpoint.
//
// Prompt text is cache-sensitive - it is part of the prompt-cache prefix - so
// every literal here is transcribed byte-for-byte from the pinned Gleam source
// and verified against hand-transcribed goldens in testdata/golden/prompt.
// Host values (dev mode, the shared safety prompt) and per-request values are
// passed in rather than read from the environment.
//
// The goldens are the only oracle for prompt bytes: the recorded OpenRouter
// fixtures carry no system prompt (their request bodies hold a single user
// message), so they cannot independently pin this text.
package prompt

import (
	"strings"

	"github.com/amurru/goatuin/internal/domain/config"
	"github.com/amurru/goatuin/internal/domain/upgrades"
	protocoltext "github.com/amurru/goatuin/internal/protocol/text"
)

// Context holds the session-stable client environment values that belong in
// the system prompt. A nil pointer means the client did not send the field.
// Per-turn values (pwd, last_command) ride in the turn-context block instead,
// so they never invalidate the cached prefix.
//
// This mirrors prompt.PromptContext in domain/prompt.gleam.
type Context struct {
	OS                *string
	Distro            *string
	Shell             *string
	PreferredLanguage *string
	PWD               *string
	LastCommand       *string
}

// EmptyContext returns a context with every field absent.
func EmptyContext() Context {
	return Context{}
}

// Host holds values that come from the host application rather than the
// request, mirroring prompt.Host in domain/prompt.gleam.
type Host struct {
	DevMode      bool
	SafetyPrompt string
}

// Select builds the system prompt selected by config.PromptFn. "concise"
// selects the concise variant; every other value (nil, "default", or an
// unrecognized string) selects the default prompt.
func Select(context Context, cfg config.Config, host Host) string {
	if cfg.PromptFn != nil && *cfg.PromptFn == "concise" {
		return BuildConcisePrompt(context, cfg, host)
	}
	return BuildSystemPrompt(context, cfg, host)
}

// BuildSystemPrompt assembles the default system prompt in the exact order of
// build_system_prompt in domain/prompt.gleam:
//
//	devMode? + base + suggestVsRun + dangerous/safety + contextDescription +
//	preferredLanguage? + turnContextParagraph + upgrades? + ptyProxy? +
//	invocations? + userContexts? + skills? + host.SafetyPrompt + "\n"
//
// followed by one non-overlapping pass collapsing runs of four newlines to
// two.
func BuildSystemPrompt(context Context, cfg config.Config, host Host) string {
	text := maybeDevMode(host) +
		baseDefaultPrompt +
		maybeSuggestVsRun(cfg) +
		dangerousCommandsSection +
		BuildContextDescription(context) +
		"\n\n" +
		maybeCallOutPreferredLanguage(context) +
		defaultTurnContextParagraph +
		maybeUpgrade(cfg.AppVersion) +
		"\n\n" +
		maybePtyProxy(cfg) +
		"\n\n" +
		maybeInvocations(cfg) +
		"\n\n" +
		maybeUserContexts(cfg) +
		"\n\n" +
		maybeSkills(cfg) +
		"\n\n" +
		host.SafetyPrompt +
		"\n"
	return collapseBlankRuns(text)
}

// BuildConcisePrompt assembles the concise system prompt in the exact order of
// build_concise_prompt in domain/prompt.gleam. It omits the verbose guidance
// and keeps the core tool-calling instructions.
func BuildConcisePrompt(context Context, cfg config.Config, host Host) string {
	text := maybeDevMode(host) +
		baseConcisePrompt +
		maybeSuggestVsRun(cfg) +
		conciseSafetySection +
		BuildContextDescription(context) +
		"\n\n" +
		maybeCallOutPreferredLanguage(context) +
		conciseTurnContextParagraph +
		maybeUpgrade(cfg.AppVersion) +
		"\n" +
		maybePtyProxy(cfg) +
		"\n" +
		maybeUserContexts(cfg) +
		"\n" +
		maybeSkills(cfg) +
		"\n" +
		host.SafetyPrompt +
		"\n"
	return collapseBlankRuns(text)
}

// collapseBlankRuns mirrors the Gleam template's
// String.replace("\n\n\n\n", "\n\n"): a single left-to-right, non-overlapping
// pass that tidies gaps left by empty optional sections. Note this is not a
// fixed-point loop - six newlines collapse to four, not two.
func collapseBlankRuns(text string) string {
	return strings.ReplaceAll(text, "\n\n\n\n", "\n\n")
}

// BuildContextDescription renders the user_environment XML block, or "" when
// no context values are present. Tag order is fixed: operating_system,
// linux_distribution, shell, preferred_language. Values are XML-escaped and
// truncated by grapheme clusters before escaping.
func BuildContextDescription(context Context) string {
	parts := make([]string, 0, 4)
	for _, field := range []struct {
		value     *string
		tag       string
		maxLength int
	}{
		{context.OS, "operating_system", 30},
		{context.Distro, "linux_distribution", 40},
		{context.Shell, "shell", 20},
		{context.PreferredLanguage, "preferred_language", 50},
	} {
		if part, ok := contextXML(field.value, field.tag, field.maxLength); ok {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return contextPreamble + contextOpen + strings.Join(parts, "\n") + contextClose
}

// TurnContext renders the per-turn context block included in every LLM call.
// The date is supplied by the host already formatted; pwd is truncated to 60
// grapheme clusters and last_command to 300.
func TurnContext(context Context, currentDate string) string {
	parts := make([]string, 0, 3)
	parts = append(parts, dateOpen+currentDate+dateClose)
	if part, ok := contextXML(context.PWD, "current_directory", 60); ok {
		parts = append(parts, part)
	}
	if part, ok := contextXML(context.LastCommand, "last_command", 300); ok {
		parts = append(parts, part)
	}
	return turnContextOpen + strings.Join(parts, "\n") + turnContextClose
}

// contextXML renders one indented XML element for a present value, XML-escaping
// the (already truncated) text. An absent value contributes nothing.
func contextXML(value *string, tag string, maxLength int) (string, bool) {
	if value == nil {
		return "", false
	}
	return "  <" + tag + ">" + XMLEscape(protocoltext.Truncate(*value, maxLength)) + "</" + tag + ">", true
}

func maybeCallOutPreferredLanguage(context Context) string {
	if context.PreferredLanguage == nil || *context.PreferredLanguage == "" {
		return ""
	}
	return preferredLanguageCallout
}

func maybeDevMode(host Host) string {
	if host.DevMode {
		return devModeNote
	}
	return ""
}

// maybeUserContexts renders the client-supplied TERMINAL.md contexts. Both the
// path and content were already truncated by the config parser.
func maybeUserContexts(cfg config.Config) string {
	if len(cfg.UserContexts) == 0 {
		return ""
	}
	lines := make([]string, len(cfg.UserContexts))
	for index, userContext := range cfg.UserContexts {
		lines[index] = userContextOpen +
			XMLEscapeAttribute(userContext.FilePath) +
			userContextMid +
			XMLEscape(userContext.Content) +
			userContextClose
	}
	return userContextsPreamble + userContextsOpen + strings.Join(lines, "\n") + userContextsClose
}

// maybeSkills renders the available-skills summary. It is gated on both the
// load_skill capability and a non-empty skill list.
func maybeSkills(cfg config.Config) string {
	if !cfg.Capabilities.LoadSkill || len(cfg.Skills) == 0 {
		return ""
	}
	lines := make([]string, len(cfg.Skills))
	for index, skill := range cfg.Skills {
		lines[index] = skillBullet + XMLEscape(skill.Name) + skillSeparator + XMLEscape(skill.Description)
	}
	overflowNote := ""
	if cfg.SkillsOverflow != nil {
		overflowNote = skillOverflowPrefix + XMLEscape(*cfg.SkillsOverflow)
	}
	return skillsSectionPreamble + strings.Join(lines, "\n") + overflowNote + "\n"
}

// maybeSuggestVsRun chooses the suggest-vs-run guidance from the execute
// capability and the client's run preference.
func maybeSuggestVsRun(cfg config.Config) string {
	if !cfg.Capabilities.ExecuteShellCommand {
		return noExecuteGuidance
	}
	switch cfg.RunPreference {
	case config.Suggest:
		return suggestPreferenceGuidance
	case config.Run:
		return runPreferenceGuidance
	default:
		return autoPreferenceGuidance
	}
}

// maybeUpgrade renders upgrade notes for anything newer than the client's
// reported version. A nil version means "unknown" and shows all notes; an
// unparseable version shows none.
func maybeUpgrade(version *string) string {
	notes := upgrades.UpgradesSince(version)
	if len(notes) == 0 {
		return ""
	}
	shown := unknownVersion
	if version != nil {
		shown = *version
	}
	return upgradeHeader + shown + upgradeMiddle + strings.Join(notes, "\n") + upgradeFooter
}

// maybePtyProxy renders the pty-proxy setup section only when the reported
// client version parses and is at least 18.17.0.
func maybePtyProxy(cfg config.Config) string {
	if cfg.AppVersion == nil {
		return ""
	}
	client, ok := upgrades.Parse(*cfg.AppVersion)
	if !ok {
		return ""
	}
	supported := upgrades.Compare(client, upgrades.Semver{Major: 18, Minor: 17, Patch: 0}) != upgrades.Lt
	if !supported {
		return ""
	}
	return ptyProxySection
}

func maybeInvocations(cfg config.Config) string {
	if cfg.Capabilities.Invocations {
		return invocationsSection
	}
	return ""
}
