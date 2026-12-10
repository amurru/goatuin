package admin

// Admin middleware (P3-04): security headers with the pinned CSP, the two
// body caps (2 MiB everywhere per D21, 4 KiB on POST /login per DEV-3), the
// session gate, and CSRF enforcement on every non-GET route. Failures render
// admin-styled pages, never bare http.Error text.

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/amurru/goatuin/internal/store"
)

// contentSecurityPolicy is pinned by the blueprint (P3-04): no inline scripts
// or styles, so every asset must be served from the app itself.
const contentSecurityPolicy = "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self'"

// setSecurityHeaders applies the headers every admin response carries.
func (app *App) setSecurityHeaders(writer http.ResponseWriter) {
	header := writer.Header()
	header.Set("Content-Security-Policy", contentSecurityPolicy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "same-origin")
}

// pageWriter records whether a response has started so panic recovery knows
// whether it may still write a 500 page. Unwrap keeps http.ResponseController
// (and MaxBytesReader's writer inspection) working through the wrapper.
type pageWriter struct {
	http.ResponseWriter
	status int
}

func (writer *pageWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *pageWriter) WriteHeader(status int) {
	if writer.status != 0 {
		return
	}
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *pageWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(data)
}

func (writer *pageWriter) written() bool {
	return writer.status != 0
}

// capBody enforces the route body limit before anything reads the body:
// POST /login gets DEV-3's 4 KiB through the login guard, every other admin
// route gets D21's 2 MiB. A Content-Length over the cap is rejected with a
// styled 413 without reading; unknown lengths fail while parsing
// (*http.MaxBytesError -> ErrBodyTooLarge -> 413).
func (app *App) capBody(writer http.ResponseWriter, request *http.Request) bool {
	if request.Method == http.MethodPost && request.URL.Path == "/login" {
		if rejection := app.guard.CheckLoginBody(writer, request); rejection != nil {
			app.renderError(writer, request, rejection.Status,
				"Request too large",
				fmt.Sprintf("The login form is limited to %d KiB.", DefaultMaxLoginBodyBytes/(1<<10)))
			return false
		}
		return true
	}

	if request.ContentLength > BodyLimit {
		app.renderError(writer, request, http.StatusRequestEntityTooLarge,
			"Request too large",
			fmt.Sprintf("The request body exceeds the %d MiB admin limit.", BodyLimit/(1<<20)))
		return false
	}
	request.Body = http.MaxBytesReader(writer, request.Body, BodyLimit)
	return true
}

// sessionHandler is a page handler that runs behind the session gate.
type sessionHandler func(writer http.ResponseWriter, request *http.Request, session store.AdminSession)

// requireSession enforces the P3-04 session policy for one route: a valid
// session cookie or a redirect to the login page, then - for every non-GET
// method - the per-session CSRF pair (cookie + hidden field). The login and
// logout POSTs are CSRF-protected too; login uses the pre-login token, which
// its handler validates itself.
func (app *App) requireSession(next sessionHandler) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		session, err := app.sessions.Authenticate(request.Context(), writer, request)
		if err != nil {
			if errors.Is(err, ErrNoSession) || errors.Is(err, ErrSessionExpired) {
				http.Redirect(writer, request, app.path("/login"), http.StatusFound)
				return
			}
			app.internalError(writer, request, err)
			return
		}

		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			if err := ValidateSessionCSRF(request, session.CSRFToken); err != nil {
				app.csrfError(writer, request, err)
				return
			}
		}

		next(writer, request, session)
	}
}

// csrfError maps a CSRF failure to its styled page: a body over the cap is a
// 413 (the form parse hit MaxBytesReader), anything else is a 403.
func (app *App) csrfError(writer http.ResponseWriter, request *http.Request, err error) {
	if errors.Is(err, ErrBodyTooLarge) {
		app.renderError(writer, request, http.StatusRequestEntityTooLarge,
			"Request too large", "The request body exceeds the admin limit.")
		return
	}
	app.renderError(writer, request, http.StatusForbidden,
		"Forbidden", "The CSRF token is missing or invalid. Reload the page and try again.")
}

// renderRejection renders a login guard refusal (429 or 503) with its
// Retry-After header. The 413 body cap is rendered by capBody instead.
func (app *App) renderRejection(writer http.ResponseWriter, request *http.Request, rejection *Rejection) {
	if rejection == nil {
		return
	}
	if rejection.RetryAfter > 0 {
		writer.Header().Set("Retry-After", strconv.Itoa(rejection.RetryAfterSeconds()))
	}
	title := http.StatusText(rejection.Status)
	message := "Too many login attempts. Try again later."
	switch rejection.Status {
	case http.StatusServiceUnavailable:
		message = "Too many concurrent sign-in attempts. Try again in a moment."
	case http.StatusRequestEntityTooLarge:
		title = "Request too large"
		message = fmt.Sprintf("The login form is limited to %d KiB.", DefaultMaxLoginBodyBytes/(1<<10))
	}
	app.renderError(writer, request, rejection.Status, title, message)
}
