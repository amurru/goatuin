package httpapi

import "strings"

// ClientVersion extracts the Atuin CLI version token from a User-Agent header.
//
// The reference splits the header at "atuin/" and takes the token up to the
// next single space (string.split(rest, " "), first element), so
// "atuin/18.24.8 atuin-ai/0.4.0" yields "18.24.8". Other whitespace (tabs,
// newlines) is not a delimiter, matching the reference. An absent marker, an
// empty token, or a header that simply has no version yields nil, which the
// prompt builder renders as the unknown/outdated wording (all upgrade notes).
func ClientVersion(userAgent string) *string {
	const marker = "atuin/"
	index := strings.Index(userAgent, marker)
	if index < 0 {
		return nil
	}

	token := userAgent[index+len(marker):]
	if end := strings.IndexByte(token, ' '); end >= 0 {
		token = token[:end]
	}
	if token == "" {
		return nil
	}
	return &token
}
