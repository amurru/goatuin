package admin

// Login DoS guard tests (P3-03 acceptance rows (a)-(e)): concurrency cap with
// an instrumented verifier, failure window with an injected clock, per-IP
// aggregate, the unaffected happy path, and DEV-3's body cap.

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// loginPost builds a form-encoded POST /login.
func loginPost(username, password string) *http.Request {
	form := url.Values{"username": {username}, "password": {password}}
	request := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

// loginAttempt is the handler shape P3-04 will use, in the documented guard
// order: body cap, form parse, rate limits, verification slot, verification,
// failure record. It returns the rejection (nil when the attempt verified) and
// the recorder.
func loginAttempt(guard *Guard, ip string, request *http.Request, verify func(password string) bool) (*Rejection, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	if rejection := guard.CheckLoginBody(recorder, request); rejection != nil {
		return rejection, recorder
	}
	if err := request.ParseForm(); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return &Rejection{Status: http.StatusRequestEntityTooLarge}, recorder
		}
		return &Rejection{Status: http.StatusBadRequest}, recorder
	}

	username := request.PostFormValue("username")
	if rejection := guard.CheckRequest(ip, username); rejection != nil {
		return rejection, recorder
	}

	var verified bool
	if rejection := guard.Run(func() { verified = verify(request.PostFormValue("password")) }); rejection != nil {
		return rejection, recorder
	}
	if !verified {
		guard.RecordFailure(ip, username)
	}
	return nil, recorder
}

// TestConcurrentVerificationsCapped is acceptance row (a): 8 concurrent wrong
// password POSTs from distinct connections, at most 2 Argon2id verifications in
// flight, the other 6 answered 503 + Retry-After: 2.
func TestConcurrentVerificationsCapped(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	passwordPHC, err := HashPassword("correct password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	var inFlight, maxInFlight atomic.Int32
	release := make(chan struct{})
	outcomes := make(chan *Rejection, 8)

	var wg sync.WaitGroup
	for index := 0; index < 8; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			ip := fmt.Sprintf("10.0.0.%d", index+1)
			username := fmt.Sprintf("user%d", index)
			if rejection := guard.CheckRequest(ip, username); rejection != nil {
				outcomes <- rejection
				return
			}
			rejection := guard.Run(func() {
				current := inFlight.Add(1)
				for {
					peak := maxInFlight.Load()
					if current <= peak || maxInFlight.CompareAndSwap(peak, current) {
						break
					}
				}
				// The instrumented Argon2id verification itself.
				if ok, verifyErr := VerifyPassword("wrong password", passwordPHC); verifyErr != nil || ok {
					t.Errorf("VerifyPassword = %v, %v; want false, nil", ok, verifyErr)
				}
				outcomes <- nil
				<-release
				inFlight.Add(-1)
			})
			if rejection != nil {
				outcomes <- rejection
			}
		}(index)
	}

	acquired := 0
	var rejections []*Rejection
	for index := 0; index < 8; index++ {
		if rejection := <-outcomes; rejection == nil {
			acquired++
		} else {
			rejections = append(rejections, rejection)
		}
	}
	close(release)
	wg.Wait()

	if acquired != 2 {
		t.Errorf("verifications admitted = %d, want exactly 2", acquired)
	}
	if len(rejections) != 6 {
		t.Errorf("rejected attempts = %d, want 6", len(rejections))
	}
	for _, rejection := range rejections {
		if rejection.Status != http.StatusServiceUnavailable {
			t.Errorf("rejection status = %d, want 503", rejection.Status)
		}
		recorder := httptest.NewRecorder()
		rejection.WriteTo(recorder)
		if header := recorder.Header().Get("Retry-After"); header != "2" {
			t.Errorf("Retry-After header = %q, want %q", header, "2")
		}
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("written status = %d, want 503", recorder.Code)
		}
	}
	if peak := maxInFlight.Load(); peak > 2 {
		t.Errorf("peak concurrent verifications = %d, want <= 2", peak)
	}
	if inFlight.Load() != 0 {
		t.Errorf("in-flight verifications after release = %d, want 0", inFlight.Load())
	}
}

// TestFailureWindowLocksAccount is acceptance row (b): 5 failures lock the
// (IP, username) pair for 15 minutes - the 6th attempt with the correct
// password is 429 without deriving - and the lock lifts after the window.
func TestFailureWindowLocksAccount(t *testing.T) {
	clock := newFakeClock(baseTime)
	guard := NewGuard(GuardOptions{Now: clock.Now})
	passwordPHC, err := HashPassword("correct password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	verify := func(password string) bool {
		ok, verifyErr := VerifyPassword(password, passwordPHC)
		if verifyErr != nil {
			t.Errorf("VerifyPassword: %v", verifyErr)
		}
		return ok
	}
	const ip = "198.51.100.7"
	const username = "admin"

	for attempt := 0; attempt < 5; attempt++ {
		rejection, _ := loginAttempt(guard, ip, loginPost(username, "wrong password"), verify)
		if rejection != nil {
			t.Fatalf("failure %d was rejected: %+v", attempt+1, rejection)
		}
	}

	derivations := 0
	countedVerify := func(password string) bool {
		derivations++
		return verify(password)
	}
	rejection, _ := loginAttempt(guard, ip, loginPost(username, "correct password"), countedVerify)
	if rejection == nil || rejection.Status != http.StatusTooManyRequests {
		t.Fatalf("6th attempt rejection = %+v, want 429", rejection)
	}
	recorder := httptest.NewRecorder()
	rejection.WriteTo(recorder)
	retryAfter, err := strconv.Atoi(recorder.Header().Get("Retry-After"))
	if err != nil || retryAfter < 1 {
		t.Errorf("Retry-After header = %q, want >= 1 second", recorder.Header().Get("Retry-After"))
	}
	if recorder.Code != http.StatusTooManyRequests {
		t.Errorf("written status = %d, want 429", recorder.Code)
	}
	if derivations != 0 {
		t.Errorf("derivations on the locked attempt = %d, want 0", derivations)
	}

	clock.Advance(15*time.Minute + time.Second)
	derivations = 0
	rejection, _ = loginAttempt(guard, ip, loginPost(username, "correct password"), countedVerify)
	if rejection != nil {
		t.Fatalf("attempt after the window rejected: %+v", rejection)
	}
	if derivations != 1 {
		t.Errorf("derivations after unlock = %d, want 1", derivations)
	}
}

// TestCookieRotationCannotBypassFailureLimit proves the rate state keys on
// (IP, username): fresh cookie values change nothing.
func TestCookieRotationCannotBypassFailureLimit(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	const ip = "198.51.100.8"
	const username = "admin"
	for attempt := 0; attempt < 5; attempt++ {
		guard.RecordFailure(ip, username)
	}
	for rotation := 0; rotation < 3; rotation++ {
		request := loginPost(username, "correct")
		request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: fmt.Sprintf("rotated-%d", rotation)})
		request.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: fmt.Sprintf("rotated-csrf-%d", rotation)})
		if rejection, _ := loginAttempt(guard, ip, request, func(string) bool { return true }); rejection == nil || rejection.Status != http.StatusTooManyRequests {
			t.Fatalf("rotation %d: rejection = %+v, want 429", rotation, rejection)
		}
	}
}

// TestPerIPAggregateLimit is acceptance row (c): the 21st login POST from one
// IP within a minute is 429, across many usernames.
func TestPerIPAggregateLimit(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	const ip = "203.0.113.9"

	for attempt := 1; attempt <= 20; attempt++ {
		if rejection := guard.CheckRequest(ip, fmt.Sprintf("user%d", attempt)); rejection != nil {
			t.Fatalf("attempt %d rejected: %+v", attempt, rejection)
		}
	}
	rejection := guard.CheckRequest(ip, "user21")
	if rejection == nil || rejection.Status != http.StatusTooManyRequests {
		t.Fatalf("21st attempt rejection = %+v, want 429", rejection)
	}
	if seconds := rejection.RetryAfterSeconds(); seconds < 1 || seconds > 60 {
		t.Errorf("Retry-After = %ds, want 1..60", seconds)
	}
	// A different IP is unaffected.
	if rejection := guard.CheckRequest("203.0.113.10", "user1"); rejection != nil {
		t.Fatalf("other IP rejected: %+v", rejection)
	}
}

// TestRecordAttemptConsumesIPBudget: a CSRF-rejected login POST spends the
// per-IP budget without recording a password failure or running a derivation;
// the 21st such POST from one IP is 429.
func TestRecordAttemptConsumesIPBudget(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	const ip = "203.0.113.20"

	for attempt := 1; attempt <= DefaultIPLimit; attempt++ {
		if rejection := guard.RecordAttempt(ip); rejection != nil {
			t.Fatalf("attempt %d rejected: %+v", attempt, rejection)
		}
	}
	rejection := guard.RecordAttempt(ip)
	if rejection == nil || rejection.Status != http.StatusTooManyRequests {
		t.Fatalf("over-budget attempt = %+v, want 429", rejection)
	}
	if seconds := rejection.RetryAfterSeconds(); seconds < 1 || seconds > 60 {
		t.Errorf("Retry-After = %ds, want 1..60", seconds)
	}
	if len(guard.failures) != 0 {
		t.Errorf("RecordAttempt recorded password failures: %v", guard.failures)
	}
	// Another IP starts with a fresh budget.
	if rejection := guard.RecordAttempt("203.0.113.21"); rejection != nil {
		t.Fatalf("other IP rejected: %+v", rejection)
	}
}

// TestCorrectLoginOutsideLimitsSucceeds is acceptance row (d).
func TestCorrectLoginOutsideLimitsSucceeds(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	passwordPHC, err := HashPassword("correct password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	derivations := 0
	rejection, _ := loginAttempt(guard, "192.0.2.1", loginPost("admin", "correct password"), func(password string) bool {
		derivations++
		ok, verifyErr := VerifyPassword(password, passwordPHC)
		if verifyErr != nil {
			t.Errorf("VerifyPassword: %v", verifyErr)
		}
		return ok
	})
	if rejection != nil {
		t.Fatalf("correct login rejected: %+v", rejection)
	}
	if derivations != 1 {
		t.Errorf("derivations = %d, want 1", derivations)
	}
}

// TestLoginBodyCap is acceptance row (e)/DEV-3: a 5 KiB POST /login is 413
// with zero derivations; a normal-size login is unaffected.
func TestLoginBodyCap(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	passwordPHC, err := HashPassword("correct password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	derivations := 0
	verify := func(password string) bool {
		derivations++
		ok, verifyErr := VerifyPassword(password, passwordPHC)
		if verifyErr != nil {
			t.Errorf("VerifyPassword: %v", verifyErr)
		}
		return ok
	}

	oversized := loginPost("admin", strings.Repeat("x", 5<<10))
	rejection, recorder := loginAttempt(guard, "192.0.2.1", oversized, verify)
	if rejection == nil || rejection.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("5 KiB login rejection = %+v, want 413", rejection)
	}
	rejection.WriteTo(recorder)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("response status = %d, want 413", recorder.Code)
	}
	if derivations != 0 {
		t.Fatalf("derivations for a 5 KiB body = %d, want 0", derivations)
	}

	rejection, _ = loginAttempt(guard, "192.0.2.1", loginPost("admin", "correct password"), verify)
	if rejection != nil {
		t.Fatalf("normal login rejected: %+v", rejection)
	}
	if derivations != 1 {
		t.Errorf("derivations for a normal login = %d, want 1", derivations)
	}
}

// TestLoginBodyCapChunked covers an unknown Content-Length: the cap trips at
// parse time and still maps to 413, not a CSRF/400.
func TestLoginBodyCapChunked(t *testing.T) {
	guard := NewGuard(GuardOptions{Now: newFakeClock(baseTime).Now})
	request := loginPost("admin", strings.Repeat("x", 5<<10))
	request.ContentLength = -1 // force the streaming (unknown length) path

	derivations := 0
	rejection, _ := loginAttempt(guard, "192.0.2.2", request, func(string) bool { derivations++; return false })
	if rejection == nil || rejection.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked 5 KiB login rejection = %+v, want 413", rejection)
	}
	if derivations != 0 {
		t.Fatalf("derivations = %d, want 0", derivations)
	}
}

// TestClientIPIgnoresProxyHeaders pins that the rate-limit key comes from the
// connection, not attacker-controlled headers.
func TestClientIPIgnoresProxyHeaders(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	request.RemoteAddr = "192.0.2.10:4321"
	request.Header.Set("X-Forwarded-For", "1.2.3.4")
	request.Header.Set("X-Real-IP", "5.6.7.8")
	if ip := ClientIP(request); ip != "192.0.2.10" {
		t.Fatalf("ClientIP = %q, want 192.0.2.10", ip)
	}

	request.RemoteAddr = "192.0.2.11"
	if ip := ClientIP(request); ip != "192.0.2.11" {
		t.Fatalf("ClientIP(no port) = %q, want 192.0.2.11", ip)
	}
}
