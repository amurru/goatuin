package safety

import "strings"

// detectForkBomb covers class 5 structurally. Go's RE2 engine has no
// backreferences, and a regex cannot express "a function that invokes itself
// through a pipe or background operator and is then invoked". The token/brace/
// pipeline analysis below recognises the canonical `:(){ :|:& };:` shape and
// named variants such as `f(){ f|f& };f` without a catastrophic pattern.
func detectForkBomb(command string) []Warning {
	return detectForkBombDepth(command, 0)
}

func detectForkBombDepth(command string, depth int) []Warning {
	if depth > 8 {
		return nil
	}
	tokens := lexShell(command)
	for i := 0; i < len(tokens); i++ {
		name, bodyStart, bodyEnd, ok := functionDefinitionAt(tokens, i)
		if !ok {
			continue
		}
		if !selfRecursiveBody(tokens[bodyStart:bodyEnd], name) {
			continue
		}
		if invokedAfter(tokens, bodyEnd+1, name) {
			return []Warning{{
				Category: ForkBomb,
				Message:  "Fork bomb detected",
			}}
		}
	}
	// bash -c '...' / sh -c '...' receives its script as one quoted word; lex
	// that script as shell code so a wrapped fork bomb is still detected.
	for _, script := range nestedShellScripts(tokens) {
		if warnings := detectForkBombDepth(script, depth+1); len(warnings) > 0 {
			return warnings
		}
	}
	return nil
}

// nestedShellScripts returns the arguments of `-c` / `--command` for shell
// command words (including combined flags such as `-lc`).
func nestedShellScripts(tokens []shellToken) []string {
	var scripts []string
	for _, segment := range splitCommandSegments(tokens, true) {
		name, commandIndex, ok := commandWord(segment)
		if !ok {
			continue
		}
		if _, ok := shellCommands[strings.ToLower(name)]; !ok {
			continue
		}
		for i := commandIndex + 1; i+1 < len(segment); i++ {
			tok := segment[i]
			if tok.kind != wordToken || !isCommandFlag(tok.text) {
				continue
			}
			if segment[i+1].kind == wordToken {
				scripts = append(scripts, segment[i+1].text)
			}
			break
		}
	}
	return scripts
}

func isCommandFlag(text string) bool {
	if text == "--command" {
		return true
	}
	if strings.HasPrefix(text, "--") || len(text) < 2 || text[0] != '-' {
		return false
	}
	return strings.ContainsRune(text[1:], 'c')
}

// functionDefinitionAt recognises `name() { ... }` and `name { ... }` (the
// latter is the source's own `:{ ... }` shape). It returns the body's half-open
// token range.
func functionDefinitionAt(tokens []shellToken, start int) (name string, bodyStart, bodyEnd int, ok bool) {
	if start >= len(tokens) || tokens[start].kind != wordToken || tokens[start].text == "" {
		return "", 0, 0, false
	}
	name = tokens[start].text

	open := start + 1
	if open+1 < len(tokens) && tokens[open].kind == punctToken && tokens[open].text == "(" &&
		tokens[open+1].kind == punctToken && tokens[open+1].text == ")" {
		open += 2
	}
	if open >= len(tokens) || tokens[open].kind != punctToken || tokens[open].text != "{" {
		return "", 0, 0, false
	}

	bodyStart = open + 1
	depth := 0
	for i := open; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind != punctToken {
			continue
		}
		switch tok.text {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				if i == bodyStart {
					return "", 0, 0, false
				}
				return name, bodyStart, i, true
			}
		}
	}
	return "", 0, 0, false
}

// selfRecursiveBody reports whether the body mentions the function name on both
// sides of a pipe or background operator. `echo f | grep f` does not match
// because grep sits between the operator and the second f.
func selfRecursiveBody(body []shellToken, name string) bool {
	for i, tok := range body {
		if tok.kind != operatorToken || (tok.text != "|" && tok.text != "&") {
			continue
		}
		before, okBefore := nearestWord(body, i, -1)
		after, okAfter := nearestWord(body, i, 1)
		if okBefore && okAfter && before == name && after == name {
			return true
		}
	}
	return false
}

func nearestWord(tokens []shellToken, from, step int) (string, bool) {
	for i := from + step; i >= 0 && i < len(tokens); i += step {
		if tokens[i].kind == wordToken {
			return tokens[i].text, true
		}
	}
	return "", false
}

// invokedAfter reports whether the next command after the definition is a call
// to the same function name.
func invokedAfter(tokens []shellToken, start int, name string) bool {
	for i := start; i < len(tokens); i++ {
		tok := tokens[i]
		switch tok.kind {
		case operatorToken:
			switch tok.text {
			case ";", "\n", "&", "&&":
				continue
			default:
				return false
			}
		case punctToken:
			return false
		case redirectToken:
			return false
		case wordToken:
			return tok.text == name
		}
	}
	return false
}
