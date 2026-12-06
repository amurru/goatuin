package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

const (
	authorizationHeader = "Authorization"
	bearerPrefix        = "Bearer "
)

// authorized reports whether the request may proceed past the CLI auth gate.
// An empty configured token leaves the surface open: the optional bearer token
// is the only CLI auth mechanism (blueprint 3.9). When a token is configured,
// the header must have the exact "Bearer <token>" form; anything else is
// unauthorized.
func authorized(request *http.Request, configuredToken string) bool {
	if configuredToken == "" {
		return true
	}
	return bearerTokenMatches(request.Header.Get(authorizationHeader), configuredToken)
}

// bearerTokenMatches enforces the exact "Bearer <token>" header shape and
// compares the token in constant time. A second space, a scheme other than
// "Bearer", a missing token, or trailing whitespace is rejected.
func bearerTokenMatches(header, expected string) bool {
	if !strings.HasPrefix(header, bearerPrefix) {
		return false
	}

	presented := header[len(bearerPrefix):]
	if presented == "" || strings.ContainsAny(presented, " \t\r\n\v\f") {
		return false
	}
	return tokensEqual(expected, presented)
}

// tokensEqual compares two tokens in constant time. Both sides are hashed to
// a fixed length first so subtle.ConstantTimeCompare sees equal-length inputs
// regardless of how long the configured and presented tokens are; the length
// of the input therefore cannot influence the comparison timing.
func tokensEqual(expected, presented string) bool {
	expectedHash := sha256.Sum256([]byte(expected))
	presentedHash := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(expectedHash[:], presentedHash[:]) == 1
}
