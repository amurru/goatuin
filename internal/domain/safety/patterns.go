package safety

import (
	"path"
	"regexp"
	"strings"
)

// Messages preserved from domain/safety.gleam @ v0.4.0 where the reference
// covered the case; the permission-root and interpreter messages are new
// goatuin messages (DEV-1).
const (
	recursiveDeleteMessage   = "Recursive delete of critical directory"
	diskWriteMessage         = "Direct disk write - will destroy data"
	filesystemDestroyMessage = "Filesystem destruction operation"
	permission777Message     = "Recursive 777 permissions - security risk"
	permissionRootMessage    = "Recursive permission change on system root - security risk"
	pipeToShellMessage       = "Piping download to shell - code execution risk"
	pipeToInterpreterMessage = "Piping download to interpreter - code execution risk"
)

// criticalRoots is the shared critical-root set. Targets are matched after
// path cleaning so trailing slashes, "//", and "/etc/.." normalise correctly.
var criticalRoots = map[string]struct{}{
	"/":      {},
	"/etc":   {},
	"/usr":   {},
	"/bin":   {},
	"/sbin":  {},
	"/lib":   {},
	"/lib64": {},
	"/boot":  {},
	"/var":   {},
	"/home":  {},
	"/dev":   {},
}

// blockDeviceNode matches the device families named by the spec, including
// partition nodes. dd/shred against a partition still destroys data, mirroring
// the source's /dev/[sh]d prefix match.
var blockDeviceNode = regexp.MustCompile(`(?i)^/dev/(?:sd[a-z]+|hd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme[0-9]+n[0-9]+|mmcblk[0-9]+)(?:p?[0-9]+)?$`)

// wholeDiskNode excludes partition nodes: "> /dev/sda" flags but
// "> /dev/sda1" stays Safe (routine partition tooling).
var wholeDiskNode = regexp.MustCompile(`(?i)^/dev/(?:sd[a-z]+|hd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme[0-9]+n[0-9]+|mmcblk[0-9]+)$`)

type tokenKind int

const (
	wordToken tokenKind = iota
	operatorToken
	punctToken
	redirectToken
)

type shellToken struct {
	kind tokenKind
	text string
}

// lexShell is a small, non-recursive shell lexer. It splits words, control
// operators (;, &&, ||, |, &, newline), braces/parentheses, and redirections,
// while stripping single/double quotes and backslash escapes. It is not a full
// POSIX parser; it only needs to expose enough structure for the detectors.
func lexShell(input string) []shellToken {
	tokens := make([]shellToken, 0, 16)
	var word strings.Builder
	active := false
	paramBraces := 0

	flush := func() {
		if active {
			tokens = append(tokens, shellToken{kind: wordToken, text: word.String()})
			word.Reset()
			active = false
		}
		paramBraces = 0
	}

	for i := 0; i < len(input); i++ {
		c := input[i]
		switch c {
		case ' ', '\t', '\r':
			flush()
		case '\n':
			flush()
			tokens = append(tokens, shellToken{kind: operatorToken, text: "\n"})
		case '\'':
			active = true
			for i++; i < len(input); i++ {
				if input[i] == '\'' {
					break
				}
				word.WriteByte(input[i])
			}
		case '"':
			active = true
			for i++; i < len(input); i++ {
				if input[i] == '\\' && i+1 < len(input) {
					i++
					word.WriteByte(input[i])
					continue
				}
				if input[i] == '"' {
					break
				}
				word.WriteByte(input[i])
			}
		case '\\':
			active = true
			if i+1 < len(input) {
				i++
				word.WriteByte(input[i])
			}
		case ';', '|', '&':
			flush()
			text := string(c)
			if i+1 < len(input) && input[i+1] == c && (c == '&' || c == '|') {
				i++
				text += string(c)
			}
			tokens = append(tokens, shellToken{kind: operatorToken, text: text})
		case '(':
			flush()
			tokens = append(tokens, shellToken{kind: punctToken, text: "("})
		case ')':
			flush()
			tokens = append(tokens, shellToken{kind: punctToken, text: ")"})
		case '{':
			// ${VAR} is a parameter expansion, not brace punctuation.
			if active && (paramBraces > 0 || word.Len() > 0 && word.String()[word.Len()-1] == '$') {
				word.WriteByte('{')
				paramBraces++
				continue
			}
			flush()
			tokens = append(tokens, shellToken{kind: punctToken, text: "{"})
		case '}':
			if paramBraces > 0 {
				word.WriteByte('}')
				paramBraces--
				continue
			}
			flush()
			tokens = append(tokens, shellToken{kind: punctToken, text: "}"})
		case '<', '>':
			flush()
			text := string(c)
			if i+1 < len(input) && input[i+1] == c {
				i++
				text += string(c)
			}
			tokens = append(tokens, shellToken{kind: redirectToken, text: text})
		default:
			active = true
			word.WriteByte(c)
		}
	}
	flush()
	return tokens
}

// splitCommandSegments splits on command separators. When includePipe is true
// the pipe is a separator too (useful for per-command parsing); when false the
// pipe stays inside the segment so pipeline analysis can see it.
func splitCommandSegments(tokens []shellToken, includePipe bool) [][]shellToken {
	isSeparator := func(tok shellToken) bool {
		if tok.kind != operatorToken {
			return false
		}
		switch tok.text {
		case ";", "&&", "||", "&", "\n":
			return true
		case "|":
			return includePipe
		}
		return false
	}
	return splitTokensBy(tokens, isSeparator)
}

func splitTokenOn(tokens []shellToken, text string) [][]shellToken {
	return splitTokensBy(tokens, func(tok shellToken) bool {
		return tok.kind == operatorToken && tok.text == text
	})
}

func splitTokensBy(tokens []shellToken, isSeparator func(shellToken) bool) [][]shellToken {
	var segments [][]shellToken
	start := 0
	for i, tok := range tokens {
		if !isSeparator(tok) {
			continue
		}
		if i > start {
			segments = append(segments, tokens[start:i])
		}
		start = i + 1
	}
	if start < len(tokens) {
		segments = append(segments, tokens[start:])
	}
	return segments
}

var wrapperCommands = map[string]struct{}{
	"busybox": {},
	"builtin": {},
	"command": {},
	"doas":    {},
	"env":     {},
	"exec":    {},
	"ionice":  {},
	"nice":    {},
	"nohup":   {},
	"setsid":  {},
	"stdbuf":  {},
	"sudo":    {},
	"time":    {},
}

var wrapperOptionsWithValue = map[string]struct{}{
	"-u": {}, "-g": {}, "-p": {}, "-C": {}, "-r": {}, "-t": {}, "-U": {},
	"--user": {}, "--group": {}, "--prompt": {}, "--host": {}, "--chdir": {},
}

// commandWord returns the command at the start of a segment, skipping
// assignments and simple wrappers (sudo, env, nohup, ...). The index is the
// command token's position so callers can parse its arguments.
func commandWord(tokens []shellToken) (string, int, bool) {
	for i := 0; i < len(tokens); {
		tok := tokens[i]
		if tok.kind != wordToken {
			return "", 0, false
		}
		text := tok.text
		if text == "" {
			i++
			continue
		}
		if isAssignment(text) {
			i++
			continue
		}
		base := commandBase(text)
		if _, ok := wrapperCommands[strings.ToLower(base)]; ok {
			i++
			i = skipWrapperOptions(tokens, i)
			continue
		}
		return base, i, true
	}
	return "", 0, false
}

func skipWrapperOptions(tokens []shellToken, i int) int {
	for i < len(tokens) {
		tok := tokens[i]
		if tok.kind != wordToken {
			break
		}
		text := tok.text
		if text == "--" {
			return i + 1
		}
		if len(text) < 2 || text[0] != '-' {
			break
		}
		if _, takesValue := wrapperOptionsWithValue[text]; takesValue && i+1 < len(tokens) && tokens[i+1].kind == wordToken {
			i += 2
			continue
		}
		i++
	}
	return i
}

func commandBase(text string) string {
	if index := strings.LastIndexByte(text, '/'); index >= 0 {
		return text[index+1:]
	}
	return text
}

func isAssignment(text string) bool {
	index := strings.IndexByte(text, '=')
	if index <= 0 {
		return false
	}
	for i := 0; i < index; i++ {
		c := text[i]
		switch {
		case c == '_':
		case c >= 'A' && c <= 'Z':
		case c >= 'a' && c <= 'z':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// isCriticalTarget reports whether a deletion/permission target is one of the
// critical roots, a wildcard directly under one, or home/current-dir-all.
func isCriticalTarget(target string) bool {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return false
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		trimmed = "/"
	}

	switch trimmed {
	case "~", "$HOME", "${HOME}", "*", "/*":
		return true
	}

	if strings.HasSuffix(trimmed, "/*") {
		base := strings.TrimSuffix(trimmed, "/*")
		switch base {
		case "~", "$HOME", "${HOME}":
			return true
		}
		if _, ok := criticalRoots[path.Clean(base)]; ok {
			return true
		}
	}
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	_, ok := criticalRoots[path.Clean(trimmed)]
	return ok
}

func hasCriticalTarget(targets []string) bool {
	for _, target := range targets {
		if isCriticalTarget(target) {
			return true
		}
	}
	return false
}

// detectDeletion covers class 1: recursive/forced deletion of / or a critical
// root, including combined, split, and long-form flags and
// --no-preserve-root anywhere in an rm command.
func detectDeletion(command string) []Warning {
	var warnings []Warning
	for _, segment := range splitCommandSegments(lexShell(command), true) {
		name, commandIndex, ok := commandWord(segment)
		if !ok || !strings.EqualFold(name, "rm") {
			continue
		}

		recursive := false
		force := false
		noPreserveRoot := false
		endOfFlags := false
		var targets []string

		for i := commandIndex + 1; i < len(segment); i++ {
			tok := segment[i]
			if tok.kind == redirectToken {
				if i+1 < len(segment) && segment[i+1].kind == wordToken {
					i++
				}
				continue
			}
			if tok.kind != wordToken {
				continue
			}
			text := tok.text
			if !endOfFlags {
				if text == "--" {
					endOfFlags = true
					continue
				}
				if strings.HasPrefix(text, "--") {
					switch strings.ToLower(text) {
					case "--recursive":
						recursive = true
					case "--force":
						force = true
					case "--no-preserve-root":
						noPreserveRoot = true
					}
					continue
				}
				if len(text) > 1 && text[0] == '-' {
					for _, flag := range text[1:] {
						if flag == 'r' || flag == 'R' {
							recursive = true
						}
						if flag == 'f' {
							force = true
						}
					}
					continue
				}
			}
			targets = append(targets, text)
		}

		if noPreserveRoot || ((recursive || force) && hasCriticalTarget(targets)) {
			warnings = append(warnings, Warning{
				Category: DestructiveDelete,
				Message:  recursiveDeleteMessage,
			})
		}
	}
	return warnings
}

// detectPermissions covers class 2: chmod -R 777 anywhere (the source's own
// pattern, now reachable) plus recursive chmod/chown on a critical root.
func detectPermissions(command string) []Warning {
	var warnings []Warning
	for _, segment := range splitCommandSegments(lexShell(command), true) {
		name, commandIndex, ok := commandWord(segment)
		if !ok {
			continue
		}
		lowerName := strings.ToLower(name)
		if lowerName != "chmod" && lowerName != "chown" {
			continue
		}

		recursive := false
		endOfFlags := false
		var operands []string

		for i := commandIndex + 1; i < len(segment); i++ {
			tok := segment[i]
			if tok.kind == redirectToken {
				if i+1 < len(segment) && segment[i+1].kind == wordToken {
					i++
				}
				continue
			}
			if tok.kind != wordToken {
				continue
			}
			text := tok.text
			if !endOfFlags {
				if text == "--" {
					endOfFlags = true
					continue
				}
				if strings.HasPrefix(text, "--") {
					if strings.EqualFold(text, "--recursive") {
						recursive = true
					}
					continue
				}
				if len(text) > 1 && text[0] == '-' {
					for _, flag := range text[1:] {
						if flag == 'r' || flag == 'R' {
							recursive = true
						}
					}
					continue
				}
			}
			operands = append(operands, text)
		}

		if lowerName == "chmod" {
			if len(operands) == 0 {
				continue
			}
			mode := operands[0]
			if recursive && (mode == "777" || mode == "0777") {
				warnings = append(warnings, Warning{
					Category: PermissionRisk,
					Message:  permission777Message,
				})
				continue
			}
			if recursive && hasCriticalTarget(operands[1:]) {
				warnings = append(warnings, Warning{
					Category: PermissionRisk,
					Message:  permissionRootMessage,
				})
			}
			continue
		}

		if recursive && len(operands) >= 2 && hasCriticalTarget(operands[1:]) {
			warnings = append(warnings, Warning{
				Category: PermissionRisk,
				Message:  permissionRootMessage,
			})
		}
	}
	return warnings
}

// detectFilesystemDestruction covers class 3: mkfs/wipefs/sgdisk invocations,
// dd writing to a block device, and shred on a block device.
func detectFilesystemDestruction(command string) []Warning {
	var warnings []Warning
	for _, segment := range splitCommandSegments(lexShell(command), true) {
		name, commandIndex, ok := commandWord(segment)
		if !ok {
			continue
		}
		lowerName := strings.ToLower(name)

		switch {
		case strings.HasPrefix(lowerName, "mkfs"), lowerName == "wipefs", lowerName == "sgdisk":
			warnings = append(warnings, Warning{
				Category: FilesystemDestroy,
				Message:  filesystemDestroyMessage,
			})
		case lowerName == "dd":
			if ddTargetsBlockDevice(segment, commandIndex) {
				warnings = append(warnings, Warning{
					Category: DiskOverwrite,
					Message:  diskWriteMessage,
				})
			}
		case lowerName == "shred":
			if shredTargetsBlockDevice(segment, commandIndex) {
				warnings = append(warnings, Warning{
					Category: DiskOverwrite,
					Message:  diskWriteMessage,
				})
			}
		}
	}
	return warnings
}

func ddTargetsBlockDevice(tokens []shellToken, commandIndex int) bool {
	for i := commandIndex + 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind != wordToken || len(tok.text) < 4 {
			continue
		}
		if !strings.EqualFold(tok.text[:3], "of=") {
			continue
		}
		if blockDeviceNode.MatchString(tok.text[3:]) {
			return true
		}
	}
	return false
}

func shredTargetsBlockDevice(tokens []shellToken, commandIndex int) bool {
	endOfFlags := false
	for i := commandIndex + 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind == redirectToken {
			if i+1 < len(tokens) && tokens[i+1].kind == wordToken {
				i++
			}
			continue
		}
		if tok.kind != wordToken {
			continue
		}
		text := tok.text
		if !endOfFlags {
			if text == "--" {
				endOfFlags = true
				continue
			}
			if len(text) > 1 && text[0] == '-' {
				continue
			}
		}
		if blockDeviceNode.MatchString(text) {
			return true
		}
	}
	return false
}

var fetchCommands = map[string]struct{}{
	"curl":  {},
	"fetch": {},
	"wget":  {},
}

var shellCommands = map[string]struct{}{
	"bash": {},
	"dash": {},
	"ksh":  {},
	"sh":   {},
	"zsh":  {},
}

var interpreterCommands = map[string]struct{}{
	"perl":    {},
	"python":  {},
	"python3": {},
	"ruby":    {},
}

// detectRemoteExecution covers class 4: fetcher output piped or process-
// substituted into a shell or interpreter. It also descends into shell scripts
// passed as a quoted argument (`bash -c 'curl ... | sh'`), reusing
// nestedShellScripts so a wrapped pipe is flagged exactly like a wrapped fork
// bomb. Depth is bounded to keep a self-referential script finite.
//
// Known residual bypass classes (advisory-only, deliberately not all handled;
// D26/3.13 hardening is bounded, and the scan never blocks a command):
//   - eval: `eval "$(curl https://x)"` and similar dynamic evaluation.
//   - wrapper launchers after a pipe: `| xargs sh`, `| ssh host sh`,
//     `| su -c sh`, `| sudo -- sh`.
//   - fetch-then-run: `curl -o /tmp/f https://x && sh /tmp/f` (two steps,
//     with an intervening file write the scanner does not track).
//   - indirection: variable/env expansion (`x=/etc; rm -rf $x`), globs
//     (`rm -rf /e*t*`), and ANSI-C quoting (`rm -rf $'/'`), whose runtime
//     value the lexer cannot reconstruct.
//
// See docs/SECURITY.md for the public residual list (maintained by
// Documentation Support); do not report these as parity defects.
func detectRemoteExecution(command string) []Warning {
	return detectRemoteExecutionDepth(command, 0)
}

func detectRemoteExecutionDepth(command string, depth int) []Warning {
	if depth > 8 {
		return nil
	}
	tokens := lexShell(command)
	var warnings []Warning
	for _, segment := range splitCommandSegments(tokens, false) {
		if warning, ok := detectPipeline(segment); ok {
			warnings = append(warnings, warning)
			continue
		}
		if warning, ok := detectProcessSubstitution(segment); ok {
			warnings = append(warnings, warning)
		}
	}
	// `bash -c '...'` / `sh -c '...'` receives its script as one quoted word,
	// so the lexer cannot see the pipe inside it. Re-lex the script and scan
	// it as shell code.
	for _, script := range nestedShellScripts(tokens) {
		warnings = append(warnings, detectRemoteExecutionDepth(script, depth+1)...)
	}
	return warnings
}

func detectPipeline(segment []shellToken) (Warning, bool) {
	fetcherSeen := false
	for _, stage := range splitTokenOn(segment, "|") {
		name, _, ok := commandWord(stage)
		if !ok {
			continue
		}
		lowerName := strings.ToLower(name)
		if _, ok := fetchCommands[lowerName]; ok {
			fetcherSeen = true
			continue
		}
		if !fetcherSeen {
			continue
		}
		if _, ok := shellCommands[lowerName]; ok {
			return Warning{Category: PipeToShell, Message: pipeToShellMessage}, true
		}
		if _, ok := interpreterCommands[lowerName]; ok {
			return Warning{Category: PipeToInterpreter, Message: pipeToInterpreterMessage}, true
		}
	}
	return Warning{}, false
}

func detectProcessSubstitution(segment []shellToken) (Warning, bool) {
	name, commandIndex, ok := commandWord(segment)
	if !ok {
		return Warning{}, false
	}
	lowerName := strings.ToLower(name)
	category := PipeToShell
	message := pipeToShellMessage
	if _, ok := interpreterCommands[lowerName]; ok {
		category = PipeToInterpreter
		message = pipeToInterpreterMessage
	} else if _, ok := shellCommands[lowerName]; !ok {
		return Warning{}, false
	}

	for i := commandIndex + 1; i+1 < len(segment); i++ {
		tok := segment[i]
		if tok.kind != redirectToken || tok.text != "<" {
			continue
		}
		if segment[i+1].kind != punctToken || segment[i+1].text != "(" {
			continue
		}
		subName, _, ok := commandWord(segment[i+2:])
		if !ok {
			continue
		}
		if _, ok := fetchCommands[strings.ToLower(subName)]; ok {
			return Warning{Category: category, Message: message}, true
		}
	}
	return Warning{}, false
}

// detectDiskWrites covers class 6: write redirection to a whole-disk node, or
// cp/mv/rsync whose destination is one. Partition nodes stay Safe.
func detectDiskWrites(command string) []Warning {
	var warnings []Warning
	tokens := lexShell(command)

	for i := 0; i+1 < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind != redirectToken || !strings.HasPrefix(tok.text, ">") {
			continue
		}
		if tokens[i+1].kind == wordToken && wholeDiskNode.MatchString(tokens[i+1].text) {
			warnings = append(warnings, Warning{
				Category: DiskOverwrite,
				Message:  diskWriteMessage,
			})
		}
	}

	for _, segment := range splitCommandSegments(tokens, true) {
		name, commandIndex, ok := commandWord(segment)
		if !ok {
			continue
		}
		switch strings.ToLower(name) {
		case "cp", "mv", "rsync":
			if destinationIsWholeDisk(segment, commandIndex) {
				warnings = append(warnings, Warning{
					Category: DiskOverwrite,
					Message:  diskWriteMessage,
				})
			}
		}
	}
	return warnings
}

func destinationIsWholeDisk(tokens []shellToken, commandIndex int) bool {
	endOfFlags := false
	var operands []string
	for i := commandIndex + 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind == redirectToken {
			if i+1 < len(tokens) && tokens[i+1].kind == wordToken {
				i++
			}
			continue
		}
		if tok.kind != wordToken {
			continue
		}
		text := tok.text
		if !endOfFlags {
			if text == "--" {
				endOfFlags = true
				continue
			}
			if len(text) > 1 && text[0] == '-' {
				continue
			}
		}
		operands = append(operands, text)
	}
	if len(operands) == 0 {
		return false
	}
	return wholeDiskNode.MatchString(operands[len(operands)-1])
}
