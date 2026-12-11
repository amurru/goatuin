package config

// Config-editor masking (P3-07, decision D15).
//
// The editor never parses and rewrites the TOML: comments, unknown keys, and
// ordering must survive a save byte-for-byte. Instead this file replaces the
// exact byte spans of inline secret values with «secret:N» placeholders in the
// raw text, and restores the original bytes when the placeholder comes back
// untouched. An edited placeholder must become an env/cmd reference; a new
// inline secret is rejected with ErrInlineSecret's message.
//
// The same file owns the D15 literal-header heuristic: a header value that is
// not a {{api_key}} template but looks like a credential is a warning (never an
// error) in the editor, and its value joins the shared DEV-4 scrub set at
// config load/reload.
//
// TOML positions come from go-toml's unstable AST, whose nodes carry the raw
// byte range of each value; that is what makes the spans exact.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"

	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
)

const (
	// PlaceholderOpen and PlaceholderClose delimit a masked secret. Guillemets
	// cannot appear in TOML syntax and are vanishingly rare in values, so a
	// placeholder is unambiguous in the raw text.
	PlaceholderOpen  = "«secret:"
	PlaceholderClose = "»"
)

// ErrInlineSecret is the exact operator-facing rejection for an edited or new
// inline secret (D15): secrets belong in env/cmd references.
var ErrInlineSecret = errors.New("secrets must be configured as env or cmd references")

// Placeholder renders the token that stands in for the index-th masked value.
func Placeholder(index int) string {
	return fmt.Sprintf("%s%d%s", PlaceholderOpen, index, PlaceholderClose)
}

// SecretSpan is one masked value: the placeholder index and the exact original
// bytes it stands for.
type SecretSpan struct {
	Index int
	Value string
}

// MaskedDocument is the editor document built from one raw TOML file.
type MaskedDocument struct {
	// Text is the TOML with every inline secret value replaced by its
	// placeholder.
	Text string
	// Spans lists the placeholders in document order.
	Spans []SecretSpan
	// Fingerprint identifies the exact (file bytes, resolved secrets) pair the
	// document was built from. The editor round-trips it as a hidden field; a
	// mismatch means the form is stale and its placeholders cannot be trusted.
	Fingerprint string
}

// maskSpan is one byte range to replace, collected before placeholders are
// numbered in document order.
type maskSpan struct {
	offset int
	length int
}

// fingerprintKey is per-process randomness. The fingerprint covers resolved
// secret values, so it is keyed: an unkeyed hash, sent to a browser that
// already sees the file text, would let anyone holding it test secret guesses
// offline. Editor forms do not outlive the process.
var fingerprintKey = func() []byte {
	key := make([]byte, 32)
	// crypto/rand.Read never returns an error (Go 1.24+): it fills the buffer
	// or panics.
	_, _ = rand.Read(key)
	return key
}()

// Fingerprint identifies the masking input - the raw bytes and the resolved
// secret values - as a keyed digest, so a stale editor form is detected without
// echoing anything. Secret length prefixes keep ("ab","c") distinct from
// ("a","bc").
func Fingerprint(data []byte, secrets []string) string {
	digest := hmac.New(sha256.New, fingerprintKey)
	digest.Write(data)
	for _, secret := range secrets {
		fmt.Fprintf(digest, "\x00%d:", len(secret))
		digest.Write([]byte(secret))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// MaskSecrets replaces every inline secret value in data with «secret:N».
//
// secrets are the resolved values of the running configuration: a header value
// that literally embeds one of them is masked whole ({{api_key}} templates are
// not - they carry no key bytes). Inline secret strings found in data itself
// join that candidate set, so a header is masked even when the running snapshot
// is older than the file being edited.
func MaskSecrets(data []byte, secrets []string) MaskedDocument {
	document := MaskedDocument{Fingerprint: Fingerprint(data, secrets)}

	candidates := append([]string(nil), secrets...)
	candidates = append(candidates, inlineSecretValues(data)...)

	var spans []maskSpan
	walkValues(data, func(path []string, node *unstable.Node) {
		switch {
		case isSecretPath(path):
			if node.Kind == unstable.String {
				spans = append(spans, maskSpan{offset: int(node.Raw.Offset), length: int(node.Raw.Length)})
			}
		case isHeaderPath(path):
			if node.Kind == unstable.String && containsAny(string(node.Data), candidates) {
				spans = append(spans, maskSpan{offset: int(node.Raw.Offset), length: int(node.Raw.Length)})
			}
		}
	})
	sort.Slice(spans, func(i, j int) bool { return spans[i].offset < spans[j].offset })

	var out strings.Builder
	out.Grow(len(data))
	previous := 0
	for _, span := range spans {
		if span.offset < previous || span.offset+span.length > len(data) {
			continue // defensive: overlapping or out-of-range spans are dropped
		}
		out.Write(data[previous:span.offset])
		index := len(document.Spans)
		out.WriteString(Placeholder(index))
		document.Spans = append(document.Spans, SecretSpan{
			Index: index,
			Value: string(data[span.offset : span.offset+span.length]),
		})
		previous = span.offset + span.length
	}
	out.Write(data[previous:])
	document.Text = out.String()
	return document
}

// RestoreSecrets puts the original bytes back for every placeholder that is
// still intact in submitted, and rejects an edited placeholder that cannot be
// mapped back or any new inline secret. The result is the exact file content to
// validate and save.
func RestoreSecrets(submitted string, baseline MaskedDocument) ([]byte, error) {
	values := make(map[int]string, len(baseline.Spans))
	for _, span := range baseline.Spans {
		values[span.Index] = span.Value
	}

	var out strings.Builder
	out.Grow(len(submitted))
	restored := make([]byteRange, 0, len(baseline.Spans))
	used := make(map[int]bool, len(baseline.Spans))
	remaining := submitted
	for {
		start := strings.Index(remaining, PlaceholderOpen)
		if start < 0 {
			out.WriteString(remaining)
			break
		}
		end := strings.Index(remaining[start:], PlaceholderClose)
		if end < 0 {
			out.WriteString(remaining)
			break
		}
		end += start + len(PlaceholderClose)
		token := remaining[start:end]

		index, ok := placeholderIndex(token)
		value, known := values[index]
		if !ok || !known || used[index] {
			return nil, ErrInlineSecret
		}
		used[index] = true

		out.WriteString(remaining[:start])
		offset := out.Len()
		out.WriteString(value)
		restored = append(restored, byteRange{start: offset, end: offset + len(value)})
		remaining = remaining[end:]
	}

	text := out.String()
	if strings.Contains(remaining, PlaceholderOpen) {
		// A dangling placeholder fragment is an edit we cannot map back to
		// original bytes; treat it like any other edited placeholder.
		return nil, ErrInlineSecret
	}
	if hasInlineSecret([]byte(text), restored) {
		return nil, ErrInlineSecret
	}
	return []byte(text), nil
}

// byteRange is one restored original-value span in the output text.
type byteRange struct {
	start int
	end   int
}

// placeholderIndex decodes «secret:N» (the token shape was already checked).
func placeholderIndex(token string) (int, bool) {
	number := strings.TrimSuffix(strings.TrimPrefix(token, PlaceholderOpen), PlaceholderClose)
	if number == "" {
		return 0, false
	}
	index := 0
	for _, digit := range number {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		index = index*10 + int(digit-'0')
	}
	return index, true
}

// hasInlineSecret reports whether text carries a plain-string secret at a
// secret key path outside the restored original spans (those are the untouched
// placeholder bytes and are legitimate inline values).
func hasInlineSecret(text []byte, restored []byteRange) bool {
	found := false
	walkValues(text, func(path []string, node *unstable.Node) {
		if found || !isSecretPath(path) || node.Kind != unstable.String {
			return
		}
		offset := int(node.Raw.Offset)
		end := offset + int(node.Raw.Length)
		for _, span := range restored {
			if offset >= span.start && end <= span.end {
				return
			}
		}
		found = true
	})
	return found
}

// inlineSecretValues lists the plain-string values configured at secret key
// paths in data (env/cmd references are tables and are skipped).
func inlineSecretValues(data []byte) []string {
	var values []string
	walkValues(data, func(path []string, node *unstable.Node) {
		if isSecretPath(path) && node.Kind == unstable.String {
			values = append(values, string(node.Data))
		}
	})
	return values
}

// isSecretPath names every TOML location that holds a secret value.
func isSecretPath(path []string) bool {
	switch strings.Join(path, ".") {
	case "api_key", "auth_token", "web_tools.brave_api_key", "web_tools.firecrawl_api_key":
		return true
	}
	return len(path) == 2 && path[0] == "models" && path[1] == "api_key"
}

// headerTables are the TOML locations whose string values are header values.
var headerTables = [][]string{
	{"request", "headers"},
	{"models", "headers"},
	{"models", "extra_headers"},
}

// isHeaderPath reports whether path is a header value inside one of the header
// tables (including dotted keys such as request.headers.Authorization).
func isHeaderPath(path []string) bool {
	for _, prefix := range headerTables {
		if len(path) <= len(prefix) {
			continue
		}
		matches := true
		for index, part := range prefix {
			if path[index] != part {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// containsAny reports whether value embeds one of the non-empty candidates.
func containsAny(value string, candidates []string) bool {
	for _, candidate := range candidates {
		if candidate != "" && strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

// walkValues visits every scalar value node of a TOML document with its full
// key path. Inline tables and arrays are descended into so `[request] headers =
// { Authorization = "..." }` is seen like its dotted spelling. A malformed
// document stops the walk; the loader reports the parse error separately.
func walkValues(data []byte, visit func(path []string, node *unstable.Node)) {
	parser := unstable.Parser{}
	parser.Reset(data)
	var tablePath []string
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			tablePath = tablePath[:0]
			keys := expression.Key()
			for keys.Next() {
				tablePath = append(tablePath, string(keys.Node().Data))
			}
		case unstable.KeyValue:
			walkKeyValue(expression, tablePath, visit)
		}
	}
}

// walkKeyValue descends one key/value expression under parent.
func walkKeyValue(node *unstable.Node, parent []string, visit func(path []string, node *unstable.Node)) {
	value := node.Child()
	if value == nil {
		return
	}
	path := append([]string(nil), parent...)
	for key := value.Next(); key != nil; key = key.Next() {
		path = append(path, string(key.Data))
	}
	walkValue(value, path, visit)
}

// walkValue descends container values and reports scalar ones.
func walkValue(node *unstable.Node, path []string, visit func(path []string, node *unstable.Node)) {
	switch node.Kind {
	case unstable.InlineTable:
		for child := node.Child(); child != nil; child = child.Next() {
			if child.Kind == unstable.KeyValue {
				walkKeyValue(child, path, visit)
			}
		}
	case unstable.Array:
		for child := node.Child(); child != nil; child = child.Next() {
			walkValue(child, path, visit)
		}
	default:
		visit(path, node)
	}
}

// ---- D15 literal-header warning heuristic ----

// LooksLikeLiteralCredential is the D15 heuristic for a header value that is
// not a {{api_key}} template: it looks like a literal credential when it
// carries a credential marker or is longer than 24 characters. It is advisory
// only - such headers are legal configuration.
func LooksLikeLiteralCredential(value string) bool {
	if strings.Contains(value, openaiendpoint.Placeholder) {
		return false
	}
	lowered := strings.ToLower(value)
	if strings.Contains(lowered, "bearer") ||
		strings.Contains(lowered, "sk-") ||
		strings.Contains(lowered, "token") ||
		strings.Contains(lowered, "key") {
		return true
	}
	return len(value) > 24
}

// HeaderWarnings names every [request.headers] entry whose value looks like a
// literal credential (D15). The name is rendered; the value never is.
func HeaderWarnings(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	var warnings []string
	for _, header := range cfg.Request.Headers {
		if LooksLikeLiteralCredential(header.Value) {
			warnings = append(warnings, "request.headers."+header.Name)
		}
	}
	return warnings
}

// ResolvedSecretValues collects every resolved secret in the snapshot.
func ResolvedSecretValues(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	values := make([]string, 0, 4+len(cfg.Models))
	add := func(secret Secret) {
		if secret.IsSet() {
			values = append(values, secret.Value())
		}
	}
	add(cfg.APIKey)
	add(cfg.AuthToken)
	add(cfg.WebTools.BraveAPIKey)
	add(cfg.WebTools.FirecrawlAPIKey)
	add(cfg.WebTools.ExaAPIKey)
	add(cfg.WebTools.TavilyAPIKey)
	for _, model := range cfg.Models {
		add(model.APIKey)
	}
	return values
}

// HeaderHeuristicValues lists every header value (request, model, and extra
// headers) that hits the D15 heuristic, deduplicated, so the shared DEV-4
// scrubber redacts it from logs, the inspector, and the dashboard.
func HeaderHeuristicValues(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	seen := make(map[string]bool)
	var values []string
	collect := func(headers []openaiendpoint.Header) {
		for _, header := range headers {
			if !LooksLikeLiteralCredential(header.Value) || seen[header.Value] {
				continue
			}
			seen[header.Value] = true
			values = append(values, header.Value)
		}
	}
	collect(cfg.Request.Headers)
	for _, model := range cfg.Models {
		collect(model.Headers)
	}
	return values
}

// ---- line-referenced validation errors ----

// docToken is one key or model alias found in the document, with its 1-based
// line, used to attribute a semantic error to a location.
type docToken struct {
	text  string
	line  int
	alias bool
}

// ErrorLine reports the 1-based line err refers to, when it can be attributed:
// TOML decode errors carry their own position; syntax errors from the AST
// parser are located at the first unparsed expression; semantic errors are
// matched against model aliases (quoted in the message) first, then against
// the longest key name the message mentions.
func ErrorLine(data []byte, err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var decodeError *toml.DecodeError
	if errors.As(err, &decodeError) {
		row, _ := decodeError.Position()
		return row, row > 0
	}
	var parserError *unstable.ParserError
	if errors.As(err, &parserError) {
		return parserErrorLine(data), true
	}

	tokens := documentTokens(data)
	message := err.Error()

	for _, token := range tokens {
		if token.alias && strings.Contains(message, `"`+token.text+`"`) {
			return token.line, true
		}
	}
	best := 0
	line := 0
	for _, token := range tokens {
		if len(token.text) > best && strings.Contains(message, token.text) {
			best = len(token.text)
			line = token.line
		}
	}
	return line, line > 0
}

// parserErrorLine locates a syntax error: the parser fails on the first
// expression it cannot parse, so the error starts at the first code byte after
// the last expression that parsed.
func parserErrorLine(data []byte) int {
	parser := unstable.Parser{}
	parser.Reset(data)
	last := 0
	for parser.NextExpression() {
		if end := expressionEnd(parser.Expression()); end > last {
			last = end
		}
	}
	return lineOf(data, skipToCode(data, last))
}

// expressionEnd is the largest raw-range end in one expression's node tree.
func expressionEnd(node *unstable.Node) int {
	end := 0
	for ; node != nil; node = node.Next() {
		if nodeEnd := int(node.Raw.Offset) + int(node.Raw.Length); nodeEnd > end {
			end = nodeEnd
		}
		if child := node.Child(); child != nil {
			if childEnd := expressionEnd(child); childEnd > end {
				end = childEnd
			}
		}
	}
	return end
}

// skipToCode advances past whitespace and comments.
func skipToCode(data []byte, offset int) int {
	for offset < len(data) {
		switch data[offset] {
		case ' ', '\t', '\r', '\n':
			offset++
		case '#':
			for offset < len(data) && data[offset] != '\n' {
				offset++
			}
		default:
			return offset
		}
	}
	return offset
}

// DescribeError renders err line-referenced against the TOML text. Every
// attributed error gets the `line N:` prefix; unattributed ones render as-is.
func DescribeError(data []byte, err error) string {
	if err == nil {
		return ""
	}
	if line, ok := ErrorLine(data, err); ok {
		return fmt.Sprintf("line %d: %v", line, err)
	}
	return err.Error()
}

// documentTokens lists the keys (full path and last segment) and model aliases
// of the document with their lines.
func documentTokens(data []byte) []docToken {
	var tokens []docToken
	parser := unstable.Parser{}
	parser.Reset(data)
	var tablePath []string
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			tablePath = tablePath[:0]
			line := 0
			keys := expression.Key()
			for keys.Next() {
				if line == 0 {
					line = lineOf(data, int(keys.Node().Raw.Offset))
				}
				tablePath = append(tablePath, string(keys.Node().Data))
			}
			if len(tablePath) > 0 {
				tokens = append(tokens, docToken{text: strings.Join(tablePath, "."), line: line})
				tokens = append(tokens, docToken{text: tablePath[len(tablePath)-1], line: line})
			}
		case unstable.KeyValue:
			value := expression.Child()
			if value == nil {
				continue
			}
			firstKey := value.Next()
			if firstKey == nil {
				continue
			}
			path := append([]string(nil), tablePath...)
			for key := firstKey; key != nil; key = key.Next() {
				path = append(path, string(key.Data))
			}
			line := lineOf(data, int(firstKey.Raw.Offset))
			tokens = append(tokens, docToken{text: strings.Join(path, "."), line: line})
			tokens = append(tokens, docToken{text: path[len(path)-1], line: line})
			if path[len(path)-1] == "alias" && value.Kind == unstable.String {
				tokens = append(tokens, docToken{text: string(value.Data), line: line, alias: true})
			}
		}
	}
	return tokens
}

// lineOf converts a byte offset to a 1-based line number.
func lineOf(data []byte, offset int) int {
	if offset < 0 {
		return 0
	}
	if offset > len(data) {
		offset = len(data)
	}
	return 1 + strings.Count(string(data[:offset]), "\n")
}
