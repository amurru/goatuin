// This file is the P1-07 SSE keepalive policy (blueprint spec P1-07).
//
// While a turn is active and the SSE stream has been silent for the configured
// interval, the driver writes one SSE comment frame. Conformant SSE parsers
// ignore comments, but they keep intermediaries (nginx defaults its
// proxy_read_timeout to 60s) from closing a healthy-but-silent connection.
//
// The policy is independent of the P1-06 inactivity watchdog: keepalive bytes
// go to the client, never to the upstream, so they are not upstream activity
// and must never reset the watchdog. The watchdog stays armed on upstream
// chunks and tool completions only.

package driver

import "time"

// KeepaliveComment is the byte-exact SSE comment frame the keepalive policy
// emits. It is deliberately a comment (a line starting with ':'), not an
// event, so released clients ignore it.
const KeepaliveComment = ": keepalive\n\n"

// KeepaliveSink is the optional EventSink extension the keepalive policy
// writes through. The production SSE sink implements it so a comment shares
// the same serialized writer as every wire frame; a sink that does not
// implement it receives no keepalives (for example a bare test sink).
type KeepaliveSink interface {
	EventSink
	// SendKeepalive writes one comment frame. A sink that has already sent
	// the turn's terminal done/error frame, or that has reported a
	// disconnect, ignores it.
	SendKeepalive()
	// LastWrite reports when this turn last wrote bytes to the client. Any
	// write resets the idle clock, so the policy re-reads it on every tick.
	LastWrite() time.Time
}

// Keepalive is one turn's idle policy. It is driven by the driver's existing
// keepalive ticker and performs the write itself through the sink. Tick is
// called from the driver goroutine only, which is also the sink's only writer,
// so no extra synchronization is needed.
type Keepalive struct {
	interval time.Duration
	sink     KeepaliveSink
	now      func() time.Time
}

// NewKeepalive builds the per-turn policy. A non-positive interval or a nil
// sink makes Tick a no-op; the driver only constructs one when the operator
// configured a cadence and the sink supports comments.
func NewKeepalive(interval time.Duration, sink KeepaliveSink, now func() time.Time) *Keepalive {
	if now == nil {
		now = time.Now
	}
	return &Keepalive{interval: interval, sink: sink, now: now}
}

// Tick writes one keepalive comment when the sink has been silent for at
// least the configured interval. The sink's LastWrite is the single source of
// truth, so a regular wire frame (or the previous keepalive) postpones the
// next comment without any state duplicated here.
func (k *Keepalive) Tick() {
	if k == nil || k.interval <= 0 || k.sink == nil {
		return
	}
	if k.now().Sub(k.sink.LastWrite()) < k.interval {
		return
	}
	k.sink.SendKeepalive()
}
