package config

// Masking and D15 tests (P3-07): byte-identical round-trip, placeholder edits,
// literal-header warnings, and line-referenced errors.

import (
	"errors"
	"strings"
	"testing"
)

// maskFixture exercises every masked location: top-level and per-model
// secrets, web-tools keys, a header embedding a key, comments, and an unknown
// key that must survive verbatim.
const maskFixture = `# operator notes stay
schema_version = 1
endpoint = "http://127.0.0.1:11434/v1"
api_key = "sk-inline-123" # trailing comment
default_model = "canned"
unknown_key = { keep = "me" }

[web_tools]
brave_api_key = "brave-456"

[request.headers]
Authorization = "Bearer sk-inline-123"
X-Title = "goatuin"

[[models]]
alias = "canned"
model = "canned"
api_key = { env = "MODEL_KEY" }

[[models]]
alias = "other"
model = "other-id"
api_key = "sk-second"
`

func maskFixtureSecrets() []string {
	return []string{"sk-inline-123", "brave-456", "sk-second"}
}

// TestMaskSecretsRoundTrip is the D15 acceptance core: saving without touching
// a placeholder restores the file byte-for-byte (comments, unknown keys, order).
func TestMaskSecretsRoundTrip(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())

	for _, secret := range maskFixtureSecrets() {
		if strings.Contains(document.Text, secret) {
			t.Errorf("masked text still contains the secret %q:\n%s", secret, document.Text)
		}
	}
	if !strings.Contains(document.Text, Placeholder(0)) {
		t.Fatalf("masked text has no placeholder:\n%s", document.Text)
	}
	if !strings.Contains(document.Text, "# operator notes stay") || !strings.Contains(document.Text, `unknown_key = { keep = "me" }`) {
		t.Errorf("masking dropped comments or unknown keys:\n%s", document.Text)
	}
	// The env reference is not an inline secret and stays readable.
	if !strings.Contains(document.Text, `api_key = { env = "MODEL_KEY" }`) {
		t.Errorf("env reference was masked:\n%s", document.Text)
	}

	restored, err := RestoreSecrets(document.Text, document)
	if err != nil {
		t.Fatalf("RestoreSecrets() error = %v", err)
	}
	if string(restored) != maskFixture {
		t.Fatalf("round trip is not byte-identical.\ngot:\n%s\nwant:\n%s", restored, maskFixture)
	}
}

// TestMaskSecretsHeaderEmbeddingKey masks a header value that literally carries
// a configured key as a whole.
func TestMaskSecretsHeaderEmbeddingKey(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())

	for _, line := range strings.Split(document.Text, "\n") {
		if strings.Contains(line, "Authorization") {
			if !strings.Contains(line, PlaceholderOpen) {
				t.Errorf("header line with an embedded key was not masked: %q", line)
			}
			return
		}
	}
	t.Fatal("Authorization header line not found")
}

// TestMaskSecretsTemplateStays keeps {{api_key}} templates readable: they carry
// no key bytes.
func TestMaskSecretsTemplateStays(t *testing.T) {
	content := `endpoint = "http://127.0.0.1:11434/v1"
[request.headers]
Authorization = "Bearer {{api_key}}"
[[models]]
alias = "canned"
model = "canned"
`
	document := MaskSecrets([]byte(content), []string{"some-resolved-key"})
	if !strings.Contains(document.Text, "Bearer {{api_key}}") {
		t.Fatalf("template header was masked:\n%s", document.Text)
	}
	if len(document.Spans) != 0 {
		t.Fatalf("Spans = %v, want none", document.Spans)
	}
}

// TestRestoreSecretsEnvReplacement: an edited placeholder replaced by an env
// reference saves.
func TestRestoreSecretsEnvReplacement(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())
	edited := strings.Replace(document.Text, Placeholder(0), `{ env = "NEW_VAR" }`, 1)

	restored, err := RestoreSecrets(edited, document)
	if err != nil {
		t.Fatalf("RestoreSecrets() error = %v", err)
	}
	if !strings.Contains(string(restored), `api_key = { env = "NEW_VAR" }`) {
		t.Fatalf("restored text missing the env reference:\n%s", restored)
	}
	for _, line := range strings.Split(string(restored), "\n") {
		if strings.HasPrefix(line, "api_key =") && strings.Contains(line, "sk-inline-123") {
			t.Fatalf("edited api_key line still carries the old inline secret: %q", line)
		}
	}
}

// TestRestoreSecretsLiteralRejected: an edited placeholder replaced by a
// literal is rejected with the exact D15 message.
func TestRestoreSecretsLiteralRejected(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())
	edited := strings.Replace(document.Text, Placeholder(0), `"sk-new-literal"`, 1)

	_, err := RestoreSecrets(edited, document)
	if !errors.Is(err, ErrInlineSecret) {
		t.Fatalf("RestoreSecrets() error = %v, want ErrInlineSecret", err)
	}
	if err.Error() != "secrets must be configured as env or cmd references" {
		t.Fatalf("message = %q", err.Error())
	}
}

// TestRestoreSecretsNewInlineSecretRejected: adding a new inline secret is
// rejected even when every placeholder is untouched.
func TestRestoreSecretsNewInlineSecretRejected(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())
	edited := "auth_token = \"brand-new-token\"\n" + document.Text

	if _, err := RestoreSecrets(edited, document); !errors.Is(err, ErrInlineSecret) {
		t.Fatalf("RestoreSecrets() error = %v, want ErrInlineSecret", err)
	}
}

// TestRestoreSecretsUnknownPlaceholderRejected: an invented placeholder index
// cannot be mapped back and is rejected.
func TestRestoreSecretsUnknownPlaceholderRejected(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())
	edited := strings.Replace(document.Text, Placeholder(0), Placeholder(99), 1)

	if _, err := RestoreSecrets(edited, document); !errors.Is(err, ErrInlineSecret) {
		t.Fatalf("RestoreSecrets() error = %v, want ErrInlineSecret", err)
	}
}

// TestRestoreSecretsDuplicatedPlaceholderRejected: one placeholder may only be
// restored once.
func TestRestoreSecretsDuplicatedPlaceholderRejected(t *testing.T) {
	document := MaskSecrets([]byte(maskFixture), maskFixtureSecrets())
	edited := document.Text + "\n# " + Placeholder(0) + "\n"

	if _, err := RestoreSecrets(edited, document); !errors.Is(err, ErrInlineSecret) {
		t.Fatalf("RestoreSecrets() error = %v, want ErrInlineSecret", err)
	}
}

// TestHeaderWarnings: a literal credential header warns by name; a template and
// a benign literal do not.
func TestHeaderWarnings(t *testing.T) {
	literal := mustLoad(t, minimalConfig(`
[request.headers]
Authorization = "Bearer sk-live-abc"`))
	warnings := HeaderWarnings(literal)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "Authorization") {
		t.Fatalf("HeaderWarnings() = %v, want one Authorization warning", warnings)
	}

	template := mustLoad(t, minimalConfig(`
api_key = "resolved-key"
[request.headers]
Authorization = "Bearer {{api_key}}"`))
	if warnings := HeaderWarnings(template); len(warnings) != 0 {
		t.Fatalf("template header warned: %v", warnings)
	}

	benign := mustLoad(t, minimalConfig(`
[request.headers]
X-Title = "goatuin"`))
	if warnings := HeaderWarnings(benign); len(warnings) != 0 {
		t.Fatalf("benign header warned: %v", warnings)
	}
}

// TestHeaderHeuristicValuesJoinScrubSet: a warned-about literal joins the
// DEV-4 scrub value set; a benign literal does not.
func TestHeaderHeuristicValuesJoinScrubSet(t *testing.T) {
	literal := mustLoad(t, minimalConfig(`
[request.headers]
X-Custom-Auth = "Bearer sk-live-abc"`))
	values := HeaderHeuristicValues(literal)
	if len(values) != 1 || values[0] != "Bearer sk-live-abc" {
		t.Fatalf("HeaderHeuristicValues() = %v", values)
	}

	benign := mustLoad(t, minimalConfig(`
[request.headers]
X-Title = "goatuin"`))
	if values := HeaderHeuristicValues(benign); len(values) != 0 {
		t.Fatalf("HeaderHeuristicValues(benign) = %v, want none", values)
	}
}

// TestFingerprintDetectsInputChanges: the hidden-field fingerprint changes with
// the file bytes and with the resolved secrets.
func TestFingerprintDetectsInputChanges(t *testing.T) {
	base := Fingerprint([]byte("a = 1"), []string{"one"})
	if base == Fingerprint([]byte("a = 2"), []string{"one"}) {
		t.Error("fingerprint ignored the file bytes")
	}
	if base == Fingerprint([]byte("a = 1"), []string{"two"}) {
		t.Error("fingerprint ignored the resolved secrets")
	}
	if base != Fingerprint([]byte("a = 1"), []string{"one"}) {
		t.Error("fingerprint is not deterministic")
	}
}

// TestErrorLineParseError: a TOML syntax error is attributed to its line.
func TestErrorLineParseError(t *testing.T) {
	text := []byte("schema_version = 1\nendpoint = \n")
	_, err := LoadBytes(text)
	if err == nil {
		t.Fatal("LoadBytes() error = nil")
	}
	line, ok := ErrorLine(text, err)
	if !ok || line != 2 {
		t.Fatalf("ErrorLine() = %d, %v; want 2, true (err %v)", line, ok, err)
	}
	if !strings.Contains(DescribeError(text, err), "line 2") {
		t.Fatalf("DescribeError() = %q, want a line 2 reference", DescribeError(text, err))
	}
}

// TestErrorLineSemanticError: a bad default_model names the line that carries
// the key.
func TestErrorLineSemanticError(t *testing.T) {
	text := []byte(minimalConfig(`default_model = "nope"`))
	_, err := LoadBytes(text)
	if err == nil {
		t.Fatal("LoadBytes() error = nil")
	}
	line, ok := ErrorLine(text, err)
	if !ok || line != 2 {
		t.Fatalf("ErrorLine() = %d, %v; want 2, true (err %v)", line, ok, err)
	}
	described := DescribeError(text, err)
	if !strings.HasPrefix(described, "line 2: ") || !strings.Contains(described, "default_model") {
		t.Fatalf("DescribeError() = %q", described)
	}
}

// TestErrorLineBadEndpoint: a non-string endpoint is attributed to its key.
func TestErrorLineBadEndpoint(t *testing.T) {
	text := []byte("endpoint = 42\n" + basicModels)
	_, err := LoadBytes(text)
	if err == nil {
		t.Fatal("LoadBytes() error = nil")
	}
	line, ok := ErrorLine(text, err)
	if !ok || line != 1 {
		t.Fatalf("ErrorLine() = %d, %v; want 1, true (err %v)", line, ok, err)
	}
}
