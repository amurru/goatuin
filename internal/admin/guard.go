package admin

// Login DoS guards (P3-03, D19).
//
// Argon2id costs 64 MiB per verification, so an unauthenticated POST /login is
// a memory/CPU amplifier unless it is throttled. Four layers, in this order
// for every login POST:
//
//  1. body cap (DEV-3): CheckLoginBody rejects bodies over 4 KiB with 413
//     before any rate state is read or any derivation starts;
//  2. failure limit: 5 failed passwords per (client IP, username) in a
//     15-minute sliding window -> 429 + Retry-After (the 6th attempt is
//     rejected even with the correct password);
//  3. per-IP aggregate: 20 login POSTs per minute per IP regardless of
//     outcome -> 429 + Retry-After (catches username spray). CSRF-rejected
//     POSTs consume this budget too (RecordAttempt) but never derive;
//  4. concurrency cap: at most 2 Argon2id verifications in flight process-wide
//     -> 503 + Retry-After: 2 without deriving anything (Run).
//
// Everything is in-memory (single binary) and keyed on IP + username, never on
// cookies, so rotating the session cookie cannot reset a counter. Client IPs
// come from the connection (ClientIP); proxy headers are deliberately ignored
// because they are spoofable.
//
// Typical handler order:
//
//	if rejection := guard.CheckLoginBody(w, r); rejection != nil { ... 413 ... }
//	username := r.PostFormValue("username")
//	if rejection := guard.CheckRequest(ClientIP(r), username); rejection != nil { ... 429 ... }
//	var verified bool
//	if rejection := guard.Run(func() { verified = verifyPassword(...) }); rejection != nil { ... 503 ... }
//	if !verified { guard.RecordFailure(ClientIP(r), username) }

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Guard defaults fixed by D19/DEV-3.
const (
	// DefaultFailureLimit is the failed-password budget per (IP, username).
	DefaultFailureLimit = 5
	// DefaultFailureWindow is the sliding window of the failure budget.
	DefaultFailureWindow = 15 * time.Minute
	// DefaultIPLimit is the login POST budget per IP.
	DefaultIPLimit = 20
	// DefaultIPWindow is the sliding window of the per-IP budget.
	DefaultIPWindow = time.Minute
	// DefaultMaxConcurrent is the process-wide Argon2id verification cap.
	DefaultMaxConcurrent = 2
	// DefaultMaxLoginBodyBytes is DEV-3's 4 KiB cap on POST /login.
	DefaultMaxLoginBodyBytes int64 = 4 << 10
	// busyRetryAfter is the Retry-After of a concurrency rejection.
	busyRetryAfter = 2 * time.Second
	// sweepThreshold bounds the in-memory maps: once a map grows past it,
	// fully expired keys are dropped on the next operation.
	sweepThreshold = 4096
)

// GuardOptions configures a Guard. Zero values select the D19 defaults.
type GuardOptions struct {
	Now               func() time.Time
	FailureLimit      int
	FailureWindow     time.Duration
	IPLimit           int
	IPWindow          time.Duration
	MaxConcurrent     int
	MaxLoginBodyBytes int64
}

// Rejection is a refused login POST: the status to answer and how long the
// client should wait. WriteTo sets Retry-After and the status.
type Rejection struct {
	Status     int
	RetryAfter time.Duration
}

// RetryAfterSeconds renders RetryAfter as whole seconds, at least 1.
func (rejection *Rejection) RetryAfterSeconds() int {
	if rejection == nil {
		return 0
	}
	seconds := int(math.Ceil(rejection.RetryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// WriteTo sends the rejection with its Retry-After header (when it carries
// one) and status code. The admin shell may render its own styled page
// instead; this is the plain fallback.
func (rejection *Rejection) WriteTo(w http.ResponseWriter) {
	if rejection == nil {
		return
	}
	if rejection.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(rejection.RetryAfterSeconds()))
	}
	http.Error(w, http.StatusText(rejection.Status), rejection.Status)
}

// failureKey is the D19 rate-limit identity: client IP plus submitted
// username. Cookies and sessions never enter it.
type failureKey struct {
	ip       string
	username string
}

// Guard holds the in-memory login limits and the verification semaphore.
type Guard struct {
	now           func() time.Time
	failureLimit  int
	failureWindow time.Duration
	ipLimit       int
	ipWindow      time.Duration
	maxLoginBody  int64
	slots         chan struct{}

	mu       sync.Mutex
	failures map[failureKey][]time.Time
	attempts map[string][]time.Time
}

// NewGuard builds a Guard with the D19 defaults for every zero option.
func NewGuard(options GuardOptions) *Guard {
	guard := &Guard{
		now:           options.Now,
		failureLimit:  options.FailureLimit,
		failureWindow: options.FailureWindow,
		ipLimit:       options.IPLimit,
		ipWindow:      options.IPWindow,
		maxLoginBody:  options.MaxLoginBodyBytes,
	}
	if guard.now == nil {
		guard.now = func() time.Time { return time.Now().UTC() }
	}
	if guard.failureLimit <= 0 {
		guard.failureLimit = DefaultFailureLimit
	}
	if guard.failureWindow <= 0 {
		guard.failureWindow = DefaultFailureWindow
	}
	if guard.ipLimit <= 0 {
		guard.ipLimit = DefaultIPLimit
	}
	if guard.ipWindow <= 0 {
		guard.ipWindow = DefaultIPWindow
	}
	maxConcurrent := options.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxConcurrent
	}
	if guard.maxLoginBody <= 0 {
		guard.maxLoginBody = DefaultMaxLoginBodyBytes
	}
	guard.slots = make(chan struct{}, maxConcurrent)
	guard.failures = make(map[failureKey][]time.Time)
	guard.attempts = make(map[string][]time.Time)
	return guard
}

// ClientIP returns the peer address of the request. X-Forwarded-For and
// friends are ignored on purpose: without a trusted proxy they are
// attacker-controlled and would let a client pick its own rate-limit bucket.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// CheckLoginBody enforces DEV-3's 4 KiB cap. A Content-Length over the cap is
// rejected immediately (413) with no body read and no rate state touched; for
// unknown lengths the body is wrapped so a later form parse fails with
// *http.MaxBytesError, which callers must also map to 413 (ErrBodyTooLarge).
func (guard *Guard) CheckLoginBody(w http.ResponseWriter, r *http.Request) *Rejection {
	if r.ContentLength > guard.maxLoginBody {
		return &Rejection{Status: http.StatusRequestEntityTooLarge}
	}
	r.Body = http.MaxBytesReader(w, r.Body, guard.maxLoginBody)
	return nil
}

// CheckRequest records one login POST and applies the failure limit and the
// per-IP aggregate, in that order. A nil result means the attempt may verify.
func (guard *Guard) CheckRequest(ip, username string) *Rejection {
	guard.mu.Lock()
	defer guard.mu.Unlock()

	now := guard.now()
	key := failureKey{ip: ip, username: username}

	failures := pruneWindow(guard.failures[key], now, guard.failureWindow)
	if len(failures) == 0 {
		delete(guard.failures, key)
	} else {
		guard.failures[key] = failures
	}

	ipRejection := guard.recordAttemptLocked(ip, now)

	if len(failures) >= guard.failureLimit {
		return &Rejection{
			Status:     http.StatusTooManyRequests,
			RetryAfter: retryAfter(failures[0], guard.failureWindow, now),
		}
	}
	if ipRejection != nil {
		return ipRejection
	}

	guard.sweepLocked(now)
	return nil
}

// RecordAttempt consumes one per-IP login POST budget slot without recording a
// password failure or consulting the failure limit. CSRF-rejected login POSTs
// call it so the D19 aggregate ("20 login POSTs per minute per IP regardless of
// outcome") counts every POST, not only ones that reach CheckRequest; no
// derivation runs for them either way. A non-nil result means the IP budget is
// exhausted.
func (guard *Guard) RecordAttempt(ip string) *Rejection {
	guard.mu.Lock()
	defer guard.mu.Unlock()

	now := guard.now()
	rejection := guard.recordAttemptLocked(ip, now)
	guard.sweepLocked(now)
	return rejection
}

// recordAttemptLocked appends one attempt for ip and returns the over-budget
// rejection, if any. The caller holds guard.mu.
func (guard *Guard) recordAttemptLocked(ip string, now time.Time) *Rejection {
	attempts := append(pruneWindow(guard.attempts[ip], now, guard.ipWindow), now)
	guard.attempts[ip] = attempts
	if len(attempts) > guard.ipLimit {
		return &Rejection{
			Status:     http.StatusTooManyRequests,
			RetryAfter: retryAfter(attempts[0], guard.ipWindow, now),
		}
	}
	return nil
}

// RecordFailure records one failed password verification for (ip, username).
// Successful verifications record nothing.
func (guard *Guard) RecordFailure(ip, username string) {
	guard.mu.Lock()
	defer guard.mu.Unlock()

	now := guard.now()
	key := failureKey{ip: ip, username: username}
	guard.failures[key] = append(pruneWindow(guard.failures[key], now, guard.failureWindow), now)
	guard.sweepLocked(now)
}

// Run acquires one of the process-wide verification slots and runs verify
// synchronously. When no slot is free it returns a 503 rejection with
// Retry-After: 2 and verify never runs (no derivation).
func (guard *Guard) Run(verify func()) *Rejection {
	select {
	case guard.slots <- struct{}{}:
	default:
		return &Rejection{Status: http.StatusServiceUnavailable, RetryAfter: busyRetryAfter}
	}
	defer func() { <-guard.slots }()
	verify()
	return nil
}

// sweepLocked drops fully expired keys once a map has grown large, keeping
// the in-memory state bounded under a spray of IPs or usernames.
func (guard *Guard) sweepLocked(now time.Time) {
	if len(guard.failures) >= sweepThreshold {
		for key, times := range guard.failures {
			if pruned := pruneWindow(times, now, guard.failureWindow); len(pruned) == 0 {
				delete(guard.failures, key)
			} else {
				guard.failures[key] = pruned
			}
		}
	}
	if len(guard.attempts) >= sweepThreshold {
		for ip, times := range guard.attempts {
			if pruned := pruneWindow(times, now, guard.ipWindow); len(pruned) == 0 {
				delete(guard.attempts, ip)
			} else {
				guard.attempts[ip] = pruned
			}
		}
	}
}

// pruneWindow drops timestamps at or before now-window. Timestamps are kept
// append-ordered, which the injected clocks guarantee.
func pruneWindow(times []time.Time, now time.Time, window time.Duration) []time.Time {
	cutoff := now.Add(-window)
	index := 0
	for index < len(times) && !times[index].After(cutoff) {
		index++
	}
	if index == 0 {
		return times
	}
	return times[index:]
}

// retryAfter is the time left until oldest leaves its window.
func retryAfter(oldest time.Time, window time.Duration, now time.Time) time.Duration {
	remaining := oldest.Add(window).Sub(now)
	if remaining < time.Nanosecond {
		remaining = time.Nanosecond
	}
	return remaining
}
