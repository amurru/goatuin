package observability

import (
	"strings"
	"sync"
	"testing"
)

func TestScrubberConfiguredSecrets(t *testing.T) {
	scrubber := NewScrubber("sk-config-secret", "env-secret-value", "cmd-secret-value")

	input := "call with sk-config-secret and env-secret-value and cmd-secret-value"
	got := scrubber.Redact(input)
	for _, secret := range []string{"sk-config-secret", "env-secret-value", "cmd-secret-value"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Redact(%q) still contains %q: %q", input, secret, got)
		}
	}
	if !strings.Contains(got, "call with ") {
		t.Fatalf("Redact(%q) = %q; safe text should stay readable", input, got)
	}
}

func TestScrubberLongestSecretWins(t *testing.T) {
	scrubber := NewScrubber("abc", "abcdef", "abcdefghi")

	got := scrubber.Redact("prefix abcdefghi suffix")
	if got != "prefix "+Redacted+" suffix" {
		t.Fatalf("Redact = %q, want %q", got, "prefix "+Redacted+" suffix")
	}
	if strings.Contains(got, "def") {
		t.Fatalf("Redact = %q; shorter secret left a fragment", got)
	}
}

func TestScrubberEmptySecretIgnored(t *testing.T) {
	scrubber := NewScrubber("", "real-secret")
	got := scrubber.Redact("please keep this readable; real-secret")
	if strings.Contains(got, "real-secret") {
		t.Fatalf("Redact = %q; configured secret leaked", got)
	}
	if !strings.Contains(got, "please keep this readable") {
		t.Fatalf("Redact = %q; empty secret must not destroy text", got)
	}
}

func TestScrubberBearerTokens(t *testing.T) {
	scrubber := NewScrubber()

	cases := []struct {
		name       string
		input      string
		wantRedact bool
	}{
		{
			name:       "authorization bearer",
			input:      "Authorization: Bearer sk-live-abcdef1234567890",
			wantRedact: true,
		},
		{
			name:       "bare bearer",
			input:      "upstream rejected Bearer eyJhbGciOiJIUzI1NiJ9",
			wantRedact: true,
		},
		{
			name:       "short bearer with digit",
			input:      "Bearer abc123",
			wantRedact: true,
		},
		{
			name:       "short bearer with symbol",
			input:      "Bearer sk-live",
			wantRedact: true,
		},
		{
			name:       "prose bearer",
			input:      "the bearer of good news",
			wantRedact: false,
		},
		{
			name:       "bearer authentication prose",
			input:      "bearer authentication failed",
			wantRedact: false,
		},
		{
			name:       "short bearer value",
			input:      "Bearer token",
			wantRedact: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubber.Redact(tc.input)
			if tc.wantRedact {
				if got == tc.input {
					t.Fatalf("Redact(%q) = %q; want a redaction", tc.input, got)
				}
				if !strings.Contains(got, Redacted) {
					t.Fatalf("Redact(%q) = %q; want marker %q", tc.input, got, Redacted)
				}
				if strings.Contains(got, "sk-live-abcdef1234567890") ||
					strings.Contains(got, "eyJhbGciOiJIUzI1NiJ9") {
					t.Fatalf("Redact(%q) = %q; bearer token leaked", tc.input, got)
				}
				return
			}
			if got != tc.input {
				t.Fatalf("Redact(%q) = %q; safe prose should be unchanged", tc.input, got)
			}
		})
	}
}

func TestScrubberFreeTextHeaders(t *testing.T) {
	scrubber := NewScrubber()

	cases := []struct {
		name       string
		input      string
		wantAbsent string
		wantKeep   string
	}{
		{
			name:       "authorization basic",
			input:      "Authorization: Basic dXNlcjpwYXNz",
			wantAbsent: "dXNlcjpwYXNz",
		},
		{
			name:       "x custom auth",
			input:      "X-Custom-Auth: literal-credential",
			wantAbsent: "literal-credential",
		},
		{
			name:       "x api key",
			input:      "x-api-key: literal-api-key",
			wantAbsent: "literal-api-key",
		},
		{
			name:       "cookie",
			input:      "Cookie: session=abc",
			wantAbsent: "session=abc",
		},
		{
			name:     "safe request id",
			input:    "X-Request-ID: req-1",
			wantKeep: "X-Request-ID: req-1",
		},
		{
			name:     "ordinary prose",
			input:    "author: alice",
			wantKeep: "author: alice",
		},
		{
			name:     "ordinary note",
			input:    "note: this is a token budget",
			wantKeep: "note: this is a token budget",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubber.Redact(tc.input)
			if tc.wantAbsent != "" && strings.Contains(got, tc.wantAbsent) {
				t.Fatalf("Redact(%q) = %q; leaked %q", tc.input, got, tc.wantAbsent)
			}
			if tc.wantKeep != "" && got != tc.wantKeep {
				t.Fatalf("Redact(%q) = %q, want unchanged %q", tc.input, got, tc.wantKeep)
			}
		})
	}
}

func TestScrubberQueryParameters(t *testing.T) {
	scrubber := NewScrubber()

	cases := []struct {
		name        string
		input       string
		wantContain string
		wantAbsent  []string
	}{
		{
			name:        "key and token and secret",
			input:       "https://api.example/v1?key=K1&token=T1&secret=S1&model=keep-me",
			wantContain: "model=keep-me",
			wantAbsent:  []string{"K1", "T1", "S1"},
		},
		{
			name:        "common spellings",
			input:       "https://api.example/v1?api_key=K2&access_token=T2&client_secret=S2&password=P2",
			wantContain: "https://api.example/v1?",
			wantAbsent:  []string{"K2", "T2", "S2", "P2"},
		},
		{
			name:        "bare query fragment",
			input:       "token=bare-token-value&keep=yes",
			wantContain: "keep=yes",
			wantAbsent:  []string{"bare-token-value"},
		},
		{
			name:        "empty value",
			input:       "https://api.example/v1?key=&model=x",
			wantContain: "model=x",
			wantAbsent:  []string{},
		},
		{
			name:        "safe query",
			input:       "https://api.example/v1?limit=10&monkey=banana",
			wantContain: "limit=10&monkey=banana",
			wantAbsent:  []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubber.Redact(tc.input)
			if tc.wantContain != "" && !strings.Contains(got, tc.wantContain) {
				t.Fatalf("Redact(%q) = %q; want it to contain %q", tc.input, got, tc.wantContain)
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(got, absent) {
					t.Fatalf("Redact(%q) = %q; leaked %q", tc.input, got, absent)
				}
			}
		})
	}
}

func TestScrubberHeaderRedaction(t *testing.T) {
	scrubber := NewScrubber("configured-secret-value")

	sensitive := []struct {
		name  string
		value string
	}{
		{"Authorization", "Basic dXNlcjpwYXNz"},
		{"authorization", "Bearer sk-live-abcdef1234567890"},
		{"Api-Key", "literal-api-key"},
		{"x-api-key", "literal-x-api-key"},
		{"X-Custom-Auth", "Bearer sk-live-abcdef1234567890"},
		{"Cookie", "session=abc"},
		{"Set-Cookie", "session=abc; HttpOnly"},
		{"x-subscription-token", "subscription-token"},
		{"Proxy-Authorization", "Basic abc"},
	}
	for _, tc := range sensitive {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubber.RedactHeader(tc.name, tc.value)
			if got != Redacted {
				t.Fatalf("RedactHeader(%q, %q) = %q, want %q", tc.name, tc.value, got, Redacted)
			}
		})
	}

	safe := []struct {
		name  string
		value string
	}{
		{"X-Request-ID", "req-123"},
		{"Content-Type", "application/json"},
		{"Accept", "text/event-stream"},
	}
	for _, tc := range safe {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubber.RedactHeader(tc.name, tc.value)
			if got != tc.value {
				t.Fatalf("RedactHeader(%q, %q) = %q; safe header must stay readable", tc.name, tc.value, got)
			}
		})
	}

	// A safe-named header still cannot smuggle a configured secret.
	if got := scrubber.RedactHeader("X-Trace", "configured-secret-value"); strings.Contains(got, "configured-secret-value") {
		t.Fatalf("RedactHeader left a configured secret in a safe-named header: %q", got)
	}
}

func TestScrubberRedactHeaders(t *testing.T) {
	scrubber := NewScrubber()
	input := map[string][]string{
		"Authorization": {"Bearer sk-live-abcdef1234567890"},
		"X-Request-ID":  {"req-123"},
	}

	got := scrubber.RedactHeaders(input)
	if got["Authorization"][0] != Redacted {
		t.Fatalf("Authorization = %q, want %q", got["Authorization"][0], Redacted)
	}
	if got["X-Request-ID"][0] != "req-123" {
		t.Fatalf("X-Request-ID = %q, want req-123", got["X-Request-ID"][0])
	}
	if input["Authorization"][0] == Redacted {
		t.Fatal("RedactHeaders mutated the input map")
	}
}

func TestScrubberSetAndAddSecrets(t *testing.T) {
	scrubber := NewScrubber("first-secret")
	if got := scrubber.Redact("first-secret"); strings.Contains(got, "first-secret") {
		t.Fatalf("initial secret not scrubbed: %q", got)
	}

	scrubber.SetSecrets([]string{"second-secret"})
	if got := scrubber.Redact("first-secret second-secret"); !strings.Contains(got, "first-secret") {
		t.Fatalf("SetSecrets should replace the set, got %q", got)
	} else if strings.Contains(got, "second-secret") {
		t.Fatalf("new secret leaked: %q", got)
	}

	scrubber.AddSecrets("third-secret")
	got := scrubber.Redact("second-secret third-secret")
	if strings.Contains(got, "second-secret") || strings.Contains(got, "third-secret") {
		t.Fatalf("AddSecrets did not extend the set: %q", got)
	}

	secrets := scrubber.Secrets()
	if len(secrets) != 2 {
		t.Fatalf("Secrets() = %v, want 2 entries", secrets)
	}
}

func TestScrubberConcurrentUse(t *testing.T) {
	scrubber := NewScrubber("initial-secret")

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = scrubber.Redact("https://x?token=abc initial-secret rotated-secret")
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			scrubber.SetSecrets([]string{"initial-secret", "rotated-secret"})
			scrubber.AddSecrets("extra-secret")
		}(i)
	}
	wg.Wait()
}

func TestSanitizeLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"newline", "line1\nline2", `line1\nline2`},
		{"carriage return", "line1\rline2", `line1\rline2`},
		{"tab", "col1\tcol2", `col1\tcol2`},
		{"nul", "a\x00b", "ab"},
		{"esc ansi", "a\x1b[31mred\x1b[0m", "a[31mred[0m"},
		{"c1 nel", "a\u0085b", "ab"},
		{"del", "a\x7fb", "ab"},
		{"unicode line separator", "a\u2028b", `a\u2028b`},
		{"unicode paragraph separator", "a\u2029b", `a\u2029b`},
		{"unicode preserved", "héllo 😀", "héllo 😀"},
		{"empty", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeLine(tc.in); got != tc.want {
				t.Fatalf("SanitizeLine(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeIdentifierCapsLength(t *testing.T) {
	input := strings.Repeat("a", MaxIdentifierLength+50)
	got := SanitizeIdentifier(input)
	if len([]rune(got)) != MaxIdentifierLength {
		t.Fatalf("SanitizeIdentifier length = %d, want %d", len([]rune(got)), MaxIdentifierLength)
	}
	if input != strings.Repeat("a", MaxIdentifierLength+50) {
		t.Fatal("SanitizeIdentifier mutated the input")
	}
}

func TestSanitizeIdentifierKeepsSafeValues(t *testing.T) {
	if got := SanitizeIdentifier("inv-123"); got != "inv-123" {
		t.Fatalf("SanitizeIdentifier = %q, want inv-123", got)
	}
	if got := SanitizeIdentifier("héllo-😀"); got != "héllo-😀" {
		t.Fatalf("SanitizeIdentifier = %q; printable Unicode should survive", got)
	}
}

func FuzzScrubber(f *testing.F) {
	for _, seed := range []string{
		"",
		"plain text",
		"Authorization: Bearer sk-live-abcdef1234567890",
		"https://api.example/v1?key=abc&token=def&secret=ghi&keep=yes",
		"prefix sk-fuzz-secret-value suffix",
		"env-fuzz-secret",
		"Bearer aaaaaaaaaaaaaaaa",
		"?key=&token=aaaaaaaaaaaaaaaa",
	} {
		f.Add(seed)
	}

	secrets := []string{"sk-fuzz-secret-value", "env-fuzz-secret"}
	scrubber := NewScrubber(secrets...)

	f.Fuzz(func(t *testing.T, input string) {
		got := scrubber.Redact(input)
		for _, secret := range secrets {
			if strings.Contains(got, secret) {
				t.Fatalf("Redact(%q) = %q; leaked %q", input, got, secret)
			}
		}
		if again := scrubber.Redact(got); again != got {
			t.Fatalf("Redact is not idempotent: first %q, second %q", got, again)
		}
	})
}

func FuzzSanitizeLine(f *testing.F) {
	for _, seed := range []string{
		"",
		"plain",
		"a\nb",
		"a\x1b[31mb",
		"a\u2028b",
		"héllo 😀",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		got := SanitizeLine(input)
		for _, r := range got {
			switch {
			case r < 0x20:
				t.Fatalf("SanitizeLine(%q) = %q; contains control rune %U", input, got, r)
			case r == 0x7f:
				t.Fatalf("SanitizeLine(%q) = %q; contains DEL", input, got)
			case r >= 0x80 && r <= 0x9f:
				t.Fatalf("SanitizeLine(%q) = %q; contains C1 control %U", input, got, r)
			case r == '\u2028' || r == '\u2029':
				t.Fatalf("SanitizeLine(%q) = %q; contains a Unicode line separator", input, got)
			}
		}
		if again := SanitizeLine(got); again != got {
			t.Fatalf("SanitizeLine is not idempotent: first %q, second %q", got, again)
		}
	})
}
