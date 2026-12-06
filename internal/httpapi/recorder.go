package httpapi

import (
	"sync"

	"github.com/amurru/goatuin/internal/instance"
)

const (
	// recorderQueueSize bounds the per-request recorder hand-off. A stalled
	// recorder drops events rather than growing an unbounded backlog; the
	// bound is what makes the best-effort promise honest (blueprint 3.11).
	recorderQueueSize = 1024
)

// bufferedRecorder is the per-request, fault-isolated wrapper around an
// instance.TurnRecorder. Every call is non-blocking: it is appended to a
// bounded queue drained by a single goroutine (preserving order), and a full
// queue drops the event. Recorder panics are recovered and never propagate.
//
// The wrapper is the controller's half of the 3.11 contract: a recorder that
// blocks or panics must never delay or fail the turn.
type bufferedRecorder struct {
	recorder  instance.TurnRecorder
	queue     chan recorderCall
	closeOnce sync.Once

	mu     sync.RWMutex
	closed bool
}

// recorderCall is one deferred recorder invocation. Closures keep this wrapper
// independent of the event-type shape.
type recorderCall func(instance.TurnRecorder)

func newBufferedRecorder(recorder instance.TurnRecorder) *bufferedRecorder {
	if recorder == nil {
		recorder = instance.NullRecorder{}
	}
	buffered := &bufferedRecorder{
		recorder: recorder,
		queue:    make(chan recorderCall, recorderQueueSize),
	}
	go buffered.drain()
	return buffered
}

// drain is the single consumer; it preserves enqueue order for every event that
// fits in the queue. It exits when Close closes the queue, after processing
// whatever is still buffered.
func (b *bufferedRecorder) drain() {
	for call := range b.queue {
		safeRecord(b.recorder, call)
	}
}

// safeRecord invokes one recorder call with panic recovery. A recovery is
// intentionally silent: the turn must not fail and recorder output is
// best-effort inspector data, not an operational log channel.
func safeRecord(recorder instance.TurnRecorder, call recorderCall) {
	defer func() {
		_ = recover()
	}()
	call(recorder)
}

// enqueue appends one call without blocking. When the queue is full the event
// is dropped (drop-newest): the turn has already moved on, and stalling would
// violate the non-blocking contract.
func (b *bufferedRecorder) enqueue(call recorderCall) {
	if call == nil {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	select {
	case b.queue <- call:
	default:
	}
}

// Close stops accepting events and returns immediately. It deliberately does
// not wait for the drain goroutine: a stalled recorder must never add latency
// (let alone the old 250 ms tail) to the request. Queued events are flushed
// asynchronously while the recorder is healthy; if it is wedged, the remaining
// queue is abandoned rather than holding the handler open. It is safe to call
// more than once.
func (b *bufferedRecorder) Close() {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		close(b.queue)
		b.mu.Unlock()
	})
}

// RequestReceived implements instance.TurnRecorder.
func (b *bufferedRecorder) RequestReceived(event instance.RequestEvent) {
	b.enqueue(func(recorder instance.TurnRecorder) { recorder.RequestReceived(event) })
}

// Frame implements instance.TurnRecorder.
func (b *bufferedRecorder) Frame(event instance.FrameEvent) {
	b.enqueue(func(recorder instance.TurnRecorder) { recorder.Frame(event) })
}

// LlmCall implements instance.TurnRecorder.
func (b *bufferedRecorder) LlmCall(event instance.LlmCallEvent) {
	b.enqueue(func(recorder instance.TurnRecorder) { recorder.LlmCall(event) })
}

// ServerTool implements instance.TurnRecorder.
func (b *bufferedRecorder) ServerTool(event instance.ServerToolEvent) {
	b.enqueue(func(recorder instance.TurnRecorder) { recorder.ServerTool(event) })
}

// Outcome implements instance.TurnRecorder.
func (b *bufferedRecorder) Outcome(event instance.OutcomeEvent) {
	b.enqueue(func(recorder instance.TurnRecorder) { recorder.Outcome(event) })
}

var _ instance.TurnRecorder = (*bufferedRecorder)(nil)
