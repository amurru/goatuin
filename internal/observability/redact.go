package observability

import (
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Redacted is the marker substituted for every credential the scrubber
// recognises. It deliberately contains no characters that a bearer-token or
// query-parameter rule would match again, so repeated redaction is stable for
// ordinary credential values.
const Redacted = "[REDACTED]"

// MaxIdentifierLength caps a sanitized client-supplied identifier. A log field
// is never allowed to grow without bound just because a client sent a long
// header value (blueprint 3.13/DEV-5).
const MaxIdentifierLength = 256

// bearerPattern matches an OAuth 2.0 bearer token in free-form text. The
// token alphabet is RFC 6750's b64token. A token is accepted when it is long
// (16+ characters) or contains a digit or symbol real tokens carry; that keeps
// ordinary English like "the bearer of good news" and "bearer authentication
// failed" readable while catching short machine-generated credentials such as
// "sk-live-abc" or "abc123".
var bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+(?:[A-Za-z0-9\-._~+/]{16,}|[A-Za-z0-9\-._~+/]*[0-9\-._~+/][A-Za-z0-9\-._~+/]*)`)

// queryParamPattern matches the redaction classes required by DEV-4: query
// parameters named key, token, or secret (plus the common API-key and
// password spellings). The value stops at the next separator, whitespace,
// quote, or fragment marker, so sibling parameters stay readable.
var queryParamPattern = regexp.MustCompile(`(?im)(^|[?&])((?:api[_-]?key|apikey|key|access[_-]?token|refresh[_-]?token|id[_-]?token|token|client[_-]?secret|secret|auth[_-]?token|password|passwd)=)[^&#\s"']*`)

// headerLinePattern scrubs credential-shaped headers that appear in free-form
// text (for example an inspector payload that contains a serialized header
// block). It is deliberately narrower than IsSensitiveHeaderName so ordinary
// prose such as "author: alice" stays readable; the structured RedactHeader
// API remains the authoritative rule for actual header names.
var headerLinePattern = regexp.MustCompile(`(?im)^([ \t]*(?:authorization|cookie|set-cookie|x-api-key|x-subscription-token|[a-z0-9-]*(?:key|token|secret)[a-z0-9-]*|x-[a-z0-9-]*auth[a-z0-9-]*)[ \t]*:[ \t]*)[^\r\n]*`)

// sensitiveHeaderWords are the case-insensitive substrings that make a header
// name credential-shaped (blueprint 3.13/DEV-4).
var sensitiveHeaderWords = []string{
	"key",
	"token",
	"secret",
	"auth",
	"cookie",
	"password",
	"credential",
}

// Scrubber removes credentials from log records, inspector payloads, and
// rendered configuration. It is safe for concurrent use: the configured secret
// set may grow or be replaced while requests are logging.
//
// One scrubber is intended to be shared by the logger and the admin surfaces
// (dashboard, inspector, config editor) so every consumer applies the same
// DEV-4 rules. The zero value is usable and redacts the heuristic classes with
// no configured secrets.
type Scrubber struct {
	mu      sync.RWMutex
	secrets []string
}

// NewScrubber builds a scrubber for the supplied configured secret values
// (API keys, bearer tokens, Brave/Firecrawl keys, and P3-07 heuristic hits).
// Empty values are ignored; longer secrets are matched first so a secret that
// contains another secret is redacted whole.
func NewScrubber(secrets ...string) *Scrubber {
	s := &Scrubber{}
	s.SetSecrets(secrets)
	return s
}

// SetSecrets replaces the configured secret set. It is called on config load
// and reload, which is how P3-07's literal-credential heuristic hits join the
// scrub set without rebuilding the logger or the admin surfaces.
func (s *Scrubber) SetSecrets(secrets []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets = normalizeSecrets(secrets)
}

// AddSecrets appends configured secrets to the current set. It is safe to call
// while other goroutines are redacting.
func (s *Scrubber) AddSecrets(secrets ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	combined := make([]string, 0, len(s.secrets)+len(secrets))
	combined = append(combined, s.secrets...)
	combined = append(combined, secrets...)
	s.secrets = normalizeSecrets(combined)
}

// Secrets returns a copy of the configured secret set, for tests and for
// consumers that need to reason about what is currently scrubbed.
func (s *Scrubber) Secrets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.secrets))
	copy(out, s.secrets)
	return out
}

// Redact removes every credential class DEV-4 names from free-form text:
// configured secret values, bearer tokens, and credential-shaped query
// parameters. It is safe to call on already-redacted text.
func (s *Scrubber) Redact(text string) string {
	if text == "" {
		return text
	}

	for _, secret := range s.snapshotSecrets() {
		text = strings.ReplaceAll(text, secret, Redacted)
	}
	text = headerLinePattern.ReplaceAllString(text, "${1}"+Redacted)
	text = queryParamPattern.ReplaceAllString(text, "${1}${2}"+Redacted)
	text = bearerPattern.ReplaceAllString(text, "Bearer "+Redacted)
	return text
}

// IsSensitiveHeaderName reports whether a header name is credential-shaped per
// DEV-4: authorization, cookie, set-cookie, and any name containing key,
// token, secret, or auth, case-insensitively.
func IsSensitiveHeaderName(name string) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	for _, word := range sensitiveHeaderWords {
		if strings.Contains(normalized, word) {
			return true
		}
	}
	return false
}

// isSensitiveHeaderAttr narrows IsSensitiveHeaderName for structured log
// attribute keys. HTTP header names are hyphenated or one of a small set of
// well-known names; generic snake_case usage fields such as tokens_per_second
// and output_tokens must stay readable, so an underscore marks a non-header
// field. The broad predicate still governs RedactHeader, where the caller has
// already established that the name is a header.
func isSensitiveHeaderAttr(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	switch normalized {
	case "authorization", "cookie", "set-cookie",
		"apikey", "api-key", "api_key",
		"x-api-key", "x_api_key",
		"x-subscription-token", "x_subscription_token",
		"proxy-authorization", "proxy_authorization":
		return true
	}
	if strings.Contains(normalized, "_") {
		return false
	}
	for _, word := range sensitiveHeaderWords {
		if strings.Contains(normalized, word) {
			return true
		}
	}
	return false
}

// RedactHeader redacts a single header value. A credential-shaped header is
// replaced wholesale (the DEV-4 gap: a literal `Authorization = "Bearer ..."`
// in an arbitrary header is invisible to value-pattern redaction but visible
// to name-based redaction); other headers still pass through the general
// scrubber so a configured secret is never leaked by a safe-named header.
func (s *Scrubber) RedactHeader(name, value string) string {
	if IsSensitiveHeaderName(name) {
		return Redacted
	}
	return s.Redact(value)
}

// RedactHeaders returns a copy of headers with every value redacted under the
// same rules. It takes map[string][]string rather than http.Header so this
// package stays net/http-free (blueprint 3.2).
func (s *Scrubber) RedactHeaders(headers map[string][]string) map[string][]string {
	if headers == nil {
		return nil
	}
	out := make(map[string][]string, len(headers))
	for name, values := range headers {
		redacted := make([]string, len(values))
		for i, value := range values {
			redacted[i] = s.RedactHeader(name, value)
		}
		out[name] = redacted
	}
	return out
}

// ReplaceAttr is the slog.ReplaceAttr hook that applies the scrubber to every
// record, at every level. Credential-shaped attribute names are redacted
// wholesale; every other string is scrubbed for secrets, bearer tokens, and
// query parameters and then single-line-escaped so a value can never forge a
// second log line.
func (s *Scrubber) ReplaceAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		return s.redactStringAttr(a.Key, a.Value.String())
	case slog.KindAny:
		switch value := a.Value.Any().(type) {
		case error:
			return slog.String(a.Key, SanitizeLine(s.Redact(value.Error())))
		case string:
			return s.redactStringAttr(a.Key, value)
		case []byte:
			return s.redactStringAttr(a.Key, string(value))
		case fmt.Stringer:
			return s.redactStringAttr(a.Key, value.String())
		default:
			return a
		}
	case slog.KindGroup:
		// A group whose name is itself credential-shaped (for example
		// slog.Group("authorization", ...)) is redacted wholesale.
		if isSensitiveHeaderAttr(a.Key) {
			return slog.String(a.Key, Redacted)
		}
		return a
	default:
		return a
	}
}

func (s *Scrubber) redactStringAttr(key, value string) slog.Attr {
	if isSensitiveHeaderAttr(key) {
		return slog.String(key, Redacted)
	}
	value = s.Redact(value)
	if isIdentifierKey(key) {
		value = SanitizeIdentifier(value)
	} else {
		value = SanitizeLine(value)
	}
	return slog.String(key, value)
}

// SanitizeLine makes a string safe to place in a single log line. It mirrors
// ffi/log.gleam's escape semantics (newline, carriage return, and tab become
// visible two-character escapes; other C0/DEL/C1 controls are dropped) and
// additionally escapes the Unicode line/paragraph separators, which some log
// viewers treat as line breaks. Printable Unicode is preserved.
func SanitizeLine(value string) string {
	if value == "" {
		return value
	}

	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\u2028':
			b.WriteString(`\u2028`)
		case '\u2029':
			b.WriteString(`\u2029`)
		default:
			switch {
			case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
				// Drop the control character: ESC is the important
				// case (it defuses ANSI escape sequences), and the
				// reference drops it too.
			default:
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// SanitizeIdentifier is SanitizeLine plus the DEV-5 length cap. It is applied
// to every client-supplied identifier before it enters a log record or an
// inspector payload. The original value is never mutated, so a request can
// still forward the unsanitized identifier to an upstream provider.
func SanitizeIdentifier(value string) string {
	value = SanitizeLine(value)
	runes := []rune(value)
	if len(runes) <= MaxIdentifierLength {
		return value
	}
	return string(runes[:MaxIdentifierLength])
}

func (s *Scrubber) snapshotSecrets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.secrets) == 0 {
		return nil
	}
	out := make([]string, len(s.secrets))
	copy(out, s.secrets)
	return out
}

func normalizeSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		out = append(out, secret)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func isIdentifierKey(key string) bool {
	switch strings.ToLower(key) {
	case "trace_id", "session_id", "invocation_id",
		"model", "model_alias", "model_id",
		"protocol", "route", "user_agent_version", "client_version":
		return true
	default:
		return false
	}
}
