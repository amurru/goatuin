// Pre-stream retry policy (blueprint P1-08).
//
// An LLM call is retried only while no response bytes have reached the loop:
// connection/dial/resolution errors and non-2xx statuses 429 and 5xx. A 2xx
// stream that fails after any bytes flowed is a mid-stream failure and is
// never retried - the client may already have received frames.
//
// `timeout_seconds` is per attempt, not per call. With the default budget
// (2 retries) and the default 300s attempt timeout the worst case a client
// can wait before an error is ~900s plus backoff, covered by SSE keepalives.
// This is intentional and must be documented in CONFIG.md (P4-04): operators
// expect per-model retry knobs to keep their usual meaning, and capping the
// aggregate would silently change retry semantics.
package driver

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultRetries is the pre-stream retry budget (2 retries, up to 3
	// attempts) when neither the model nor a test override supplies one.
	defaultRetries = 2
	// defaultRetryBase is the exponential backoff base: 500ms * 2^attempt.
	defaultRetryBase = 500 * time.Millisecond
	// defaultRetryCap bounds the computed backoff. A larger provider
	// Retry-After still wins (see retryPolicy.wait).
	defaultRetryCap = 8 * time.Second
)

// retryPolicy is one LLM call's timing policy: the per-attempt total timeout,
// the retry budget, and the backoff parameters. It is built from the driver
// defaults plus the per-turn Context overrides.
type retryPolicy struct {
	// timeout bounds one attempt. Zero disables the attempt deadline.
	timeout time.Duration
	// retries is the number of retries after the first attempt.
	retries int
	base    time.Duration
	cap     time.Duration
	// jitter returns a fraction in [0, 1] applied as full jitter to the
	// exponential base. It is injectable for deterministic tests.
	jitter func() float64
}

// attempts reports the total number of upstream attempts this policy allows.
func (p retryPolicy) attempts() int {
	if p.retries < 0 {
		return 1
	}
	return p.retries + 1
}

// wait returns the effective delay before the retry following the given
// zero-based attempt. The computed backoff is capped, then raised to the
// provider's Retry-After when that is larger: jitter never shortens a wait the
// provider asked for, and a Retry-After beyond the cap wins outright.
func (p retryPolicy) wait(attempt int, retryAfter time.Duration) time.Duration {
	delay := retryBackoff(attempt, p.base, p.cap, p.jitter())
	if retryAfter > delay {
		return retryAfter
	}
	return delay
}

// retryBackoff computes 500ms * 2^attempt plus full jitter of that base,
// capped at max. jitterFraction is clamped to [0, 1]; 0 yields the bare
// exponential term.
func retryBackoff(attempt int, base, maximum time.Duration, jitterFraction float64) time.Duration {
	if base <= 0 {
		return 0
	}
	if attempt < 0 {
		attempt = 0
	}

	exponential := base
	for step := 0; step < attempt; step++ {
		if exponential >= maximum {
			break
		}
		exponential *= 2
	}
	if exponential > maximum {
		exponential = maximum
	}

	if jitterFraction < 0 {
		jitterFraction = 0
	}
	if jitterFraction >= 1 {
		jitterFraction = 1
	}
	delay := exponential + time.Duration(jitterFraction*float64(exponential))
	if delay > maximum {
		delay = maximum
	}
	return delay
}

// retriableStatus reports whether a pre-stream status is worth another
// attempt: provider rate limiting and server-side outages only. Every other
// non-2xx status is deterministic for the same request.
func retriableStatus(status int) bool {
	return status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

// parseRetryAfter reads the seconds form of Retry-After. An absent, malformed,
// or non-positive value yields zero so the computed backoff applies. The
// HTTP-date form is deliberately ignored: the blueprint specifies seconds, and
// a clock-skewed date is not a better signal than the policy's own backoff.
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// waitBeforeRetry performs the backoff for one retry. The wait is split into
// chunks no longer than half the inactivity watchdog so a deliberate,
// provider-requested pause cannot be mistaken for a dead upstream: each chunk
// is preceded by an empty stream batch, which emits nothing to the client but
// counts as upstream-call activity for the driver's watchdog.
func (d *Driver) waitBeforeRetry(ctx context.Context, wait time.Duration, out chan<- streamBatch) error {
	if wait <= 0 {
		return nil
	}
	chunk := wait
	if d.inactivityTimeout > 0 {
		if half := d.inactivityTimeout / 2; half > 0 && chunk > half {
			chunk = half
		}
	}
	for {
		if !sendStreamBatch(ctx, out, streamBatch{}) {
			return ctx.Err()
		}
		pause := chunk
		if pause > wait {
			pause = wait
		}
		if err := d.sleep(ctx, pause); err != nil {
			return err
		}
		wait -= pause
		if wait <= 0 {
			return nil
		}
	}
}

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// randomJitter is the production full-jitter source.
func randomJitter() float64 { return rand.Float64() }
