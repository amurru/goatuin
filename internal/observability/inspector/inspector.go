// Package inspector is the P3-06 request/turn inspector: an in-memory ring of
// the last requests with full detail, plus a bounded hand-off to the
// persistence leg.
//
// It implements the 3.11 instance.TurnRecorder contract and invents no event
// vocabulary of its own. Every call is best-effort and non-blocking:
//
//   - The ring is filled synchronously at emit time (cheap, no I/O), so it
//     shows a turn even when the persistence queue is stalled and dropping.
//   - Only the DB leg is queued. The queue is bounded at 1024 events,
//     drop-OLDEST when full (D20), and every drop increments
//     goatuin_inspector_dropped_total; the depth is published as
//     goatuin_inspector_queue_depth.
//
// Payload capture follows inspector.content: "full" keeps redacted, truncated
// payloads (D8), "off" keeps metadata only (frame type, time, delivered flag,
// original size). Redaction is the shared DEV-4 scrubber; client identifiers
// are single-line-escaped and capped per DEV-5 before they are stored anywhere.
//
// The package lives one level below internal/observability because
// internal/instance imports internal/observability (its metrics and logger):
// a type that implements instance.TurnRecorder must import internal/instance,
// so it cannot live in the same package without an import cycle.
package inspector

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

const (
	// DefaultRingSize is the number of most recent requests kept in memory.
	DefaultRingSize = 200
	// DefaultQueueSize is the bounded persistence hand-off (D20).
	DefaultQueueSize = 1024
	// DefaultFrameLimit bounds one request's recorded frame timeline. Muted
	// (Delivered false) frames are ordinary entries, never filtered; only a
	// pathological turn long enough to exceed the cap loses its oldest frames.
	DefaultFrameLimit = 1024
	// DefaultMaxPayloadBytes is the per-payload cap (D8, inspector.max_payload_bytes).
	DefaultMaxPayloadBytes = 4096
	// ContentFull captures redacted, truncated payloads (D8 default).
	ContentFull = "full"
	// ContentOff captures metadata only: type, time, delivered flag, size.
	ContentOff = "off"

	truncationMarker = "...[truncated]"
)

// Options configures the process-wide Ring. Zero values select the defaults.
type Options struct {
	// RingSize is how many recent requests stay in memory.
	RingSize int
	// QueueSize is the persistence queue bound.
	QueueSize int
	// FrameLimit bounds one request's frame timeline.
	FrameLimit int
	// Metrics receives the drop counter and queue-depth gauge. Nil discards.
	Metrics *observability.Metrics
	// Scrubber is the shared DEV-4 redactor. Nil uses an empty scrubber (the
	// heuristic rules still apply).
	Scrubber *observability.Scrubber
	// Logger receives queue-worker panics. Nil discards them.
	Logger *slog.Logger
	// Clock supplies timestamps for events that carry none. Nil uses time.Now.
	Clock func() time.Time
}

func (options Options) normalized() Options {
	if options.RingSize <= 0 {
		options.RingSize = DefaultRingSize
	}
	if options.QueueSize <= 0 {
		options.QueueSize = DefaultQueueSize
	}
	if options.FrameLimit <= 0 {
		options.FrameLimit = DefaultFrameLimit
	}
	if options.Scrubber == nil {
		options.Scrubber = &observability.Scrubber{}
	}
	if options.Clock == nil {
		options.Clock = func() time.Time { return time.Now().UTC() }
	}
	return options
}

// CaptureOptions is the per-generation payload policy (inspector.content and
// inspector.max_payload_bytes). It is read per request so a reload applies
// without rebuilding the process-wide ring.
type CaptureOptions struct {
	// Content is "full" (or empty) or "off".
	Content string
	// MaxPayloadBytes truncates each stored payload; <= 0 selects 4096.
	MaxPayloadBytes int
}

func (capture CaptureOptions) normalized(fallbackMax int) CaptureOptions {
	if capture.Content == "" {
		capture.Content = ContentFull
	}
	if capture.MaxPayloadBytes <= 0 {
		capture.MaxPayloadBytes = fallbackMax
	}
	if capture.MaxPayloadBytes <= 0 {
		capture.MaxPayloadBytes = DefaultMaxPayloadBytes
	}
	return capture
}

func (capture CaptureOptions) payloadsOff() bool {
	return capture.Content == ContentOff
}

// Frame is one recorded frame with its capture metadata.
type Frame struct {
	At time.Time
	// Type is status, text, tool_call, tool_result, done, or error.
	Type string
	// Payload is the redacted, truncated wire payload (empty when capture is
	// off).
	Payload string
	// Size is the payload's original byte length, kept even when capture is
	// off ("sizes + shapes").
	Size int
	// Delivered is false for frames muted by a client disconnect.
	Delivered bool
}

// LlmCall is one completed (or failed) LLM call.
type LlmCall struct {
	Iteration   int
	Model       string
	TTFTms      *int
	DurationMs  int
	Usage       usage.Usage
	NoUsageData bool
}

// ServerTool is one completed server tool.
type ServerTool struct {
	Name       string
	DurationMs int
	IsError    bool
}

// Outcome is the terminal request outcome.
type Outcome struct {
	Outcome     string
	ErrorCode   string
	ErrorDetail string
	DurationMs  int
	LlmCalls    int
	Usage       usage.Usage
}

// Entry is one request's full inspector detail. Entries are filled while the
// request runs and read through Ring.Snapshot.
type Entry struct {
	// ID is a process-wide monotonic sequence assigned at RequestReceived.
	ID        uint64
	Request   instance.RequestEvent
	StartedAt time.Time

	Frames        []Frame
	DroppedFrames int
	LlmCalls      []LlmCall
	ServerTools   []ServerTool
	Outcome       *Outcome

	finished bool
}

// clone deep-copies the entry so a snapshot never aliases live ring state.
func (entry *Entry) clone() Entry {
	out := *entry
	out.Frames = append([]Frame(nil), entry.Frames...)
	out.LlmCalls = append([]LlmCall(nil), entry.LlmCalls...)
	out.ServerTools = append([]ServerTool(nil), entry.ServerTools...)
	if entry.Outcome != nil {
		outcome := *entry.Outcome
		out.Outcome = &outcome
	}
	return out
}

// Ring is the process-wide inspector state: the bounded recent-request ring
// and the bounded persistence queue. It is safe for concurrent use and lives
// for the process lifetime (one per process, shared by every request and by
// every reloaded generation).
type Ring struct {
	options Options

	mu      sync.Mutex
	entries []*Entry
	nextID  uint64
	// nextRequestKey identifies one request's events across the persistence
	// queue so a drop can discard the request as a unit (L1).
	nextRequestKey atomic.Uint64

	queue     *eventQueue
	closeOnce sync.Once

	// fault is a test seam: it runs before each isolated operation so a test
	// can prove a recorder failure never escapes. Nil in production.
	fault func(operation string)
}

// NewRing builds the process-wide ring and starts its persistence worker.
func NewRing(options Options) *Ring {
	ring := &Ring{options: options.normalized()}
	ring.queue = newEventQueue(ring.options.QueueSize, ring.options.Metrics, ring.options.Logger)
	return ring
}

// Close stops accepting persistence events. Queued events are still drained
// asynchronously by the worker; Close never waits on a stalled store.
func (ring *Ring) Close() {
	ring.closeOnce.Do(func() {
		ring.queue.close()
	})
}

// Len reports how many requests currently sit in the ring.
func (ring *Ring) Len() int {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	return len(ring.entries)
}

// QueueDepth reports the current persistence queue depth.
func (ring *Ring) QueueDepth() int {
	return ring.queue.depth()
}

// Snapshot returns a deep copy of the ring, newest request first.
func (ring *Ring) Snapshot() []Entry {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	out := make([]Entry, 0, len(ring.entries))
	for index := len(ring.entries) - 1; index >= 0; index-- {
		out = append(out, ring.entries[index].clone())
	}
	return out
}

// Lookup returns a deep copy of the ring entry for one request trace id. It is
// how the admin request detail renders a turn that is still running (or whose
// persistence events were dropped) from the in-memory ring instead of the
// stored row. The zero Entry and false report a ring miss.
func (ring *Ring) Lookup(traceID string) (Entry, bool) {
	if traceID == "" {
		return Entry{}, false
	}
	ring.mu.Lock()
	defer ring.mu.Unlock()
	for index := len(ring.entries) - 1; index >= 0; index-- {
		if ring.entries[index].Request.TraceID == traceID {
			return ring.entries[index].clone(), true
		}
	}
	return Entry{}, false
}

// Recorder returns the TurnRecorder for one request: it fills the shared ring
// synchronously and hands the persistence leg to next through the shared
// bounded queue. The returned recorder is per-request on purpose - the 3.11
// events after RequestReceived carry no request identity, so a shared recorder
// could not correlate concurrent turns.
func (ring *Ring) Recorder(next instance.TurnRecorder, capture CaptureOptions) *RingInspector {
	if next == nil {
		next = instance.NullRecorder{}
	}
	return &RingInspector{
		ring:    ring,
		next:    next,
		key:     ring.nextRequestKey.Add(1),
		capture: capture.normalized(DefaultMaxPayloadBytes),
	}
}

// safely runs one isolated operation. A panic (a recorder bug or a fault-
// injected test failure) is recovered and logged, never propagated: the turn
// must never fail because its inspector did.
func (ring *Ring) safely(operation string, run func()) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if ring.options.Logger != nil {
				// The panic value is deliberately not logged: it can carry
				// request data.
				ring.options.Logger.Error("inspector operation panicked", "operation", operation)
			}
		}
	}()
	if ring.fault != nil {
		ring.fault(operation)
	}
	run()
}

// sanitizeIdentifier applies the shared DEV-4 redaction and DEV-5 single-line
// escaping plus length cap to one client-supplied identifier.
func (ring *Ring) sanitizeIdentifier(value string) string {
	return observability.SanitizeIdentifier(ring.options.Scrubber.Redact(value))
}

// sanitizeRequest cleans every client-supplied identifier before the event is
// stored or persisted. The original values already went to the wire; they are
// never persisted.
func (ring *Ring) sanitizeRequest(event instance.RequestEvent) instance.RequestEvent {
	event.TraceID = ring.sanitizeIdentifier(event.TraceID)
	event.SessionID = ring.sanitizeIdentifier(event.SessionID)
	event.InvocationID = ring.sanitizeIdentifier(event.InvocationID)
	event.ModelAlias = ring.sanitizeIdentifier(event.ModelAlias)
	event.ModelID = ring.sanitizeIdentifier(event.ModelID)
	event.Protocol = ring.sanitizeIdentifier(event.Protocol)
	event.ClientVersion = ring.sanitizeIdentifier(event.ClientVersion)
	event.PromptSHA256 = ring.sanitizeIdentifier(event.PromptSHA256)
	return event
}

// appendEntry admits one request into the ring, evicting the oldest when full.
func (ring *Ring) appendEntry(entry *Entry) {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	ring.nextID++
	entry.ID = ring.nextID
	if len(ring.entries) == ring.options.RingSize {
		copy(ring.entries, ring.entries[1:])
		ring.entries = ring.entries[:len(ring.entries)-1]
	}
	ring.entries = append(ring.entries, entry)
}

// RingInspector is one request's instance.TurnRecorder: it captures into the
// shared Ring and forwards the persistence leg to next. The zero value is not
// usable; build one with Ring.Recorder.
type RingInspector struct {
	ring    *Ring
	next    instance.TurnRecorder
	capture CaptureOptions
	entry   atomic.Pointer[Entry]
	// key identifies this request's queue entries; dropped is set when the
	// queue discards the request, after which later events are ignored
	// instead of silently no-oping in the persistence leg (L1).
	key     uint64
	dropped atomic.Bool
}

var _ instance.TurnRecorder = (*RingInspector)(nil)

// RequestReceived implements instance.TurnRecorder.
func (inspector *RingInspector) RequestReceived(event instance.RequestEvent) {
	inspector.ring.safely("request_received", func() {
		event = inspector.ring.sanitizeRequest(event)
		// The request payload is the raw chat body (not an identifier): it is
		// DEV-4-redacted and truncated, never single-line escaped. "off"
		// stores zero payload bytes, like every other capture.
		if inspector.capture.payloadsOff() {
			event.RequestPayload = ""
		} else {
			event.RequestPayload = truncatePayload(
				inspector.ring.options.Scrubber.Redact(event.RequestPayload),
				inspector.capture.MaxPayloadBytes,
			)
		}
		if event.StartedAt.IsZero() {
			event.StartedAt = inspector.ring.options.Clock()
		}
		entry := &Entry{Request: event, StartedAt: event.StartedAt}
		inspector.ring.appendEntry(entry)
		inspector.entry.Store(entry)
		inspector.enqueue(func() { inspector.next.RequestReceived(event) }, true)
	})
}

// Frame implements instance.TurnRecorder. Muted frames (Delivered false) are
// recorded like any other: a cancelled turn keeps its complete timeline.
func (inspector *RingInspector) Frame(event instance.FrameEvent) {
	inspector.ring.safely("frame", func() {
		view, outbound := inspector.captureFrame(event)
		inspector.ring.safely("frame.ring", func() { inspector.appendFrame(view) })
		inspector.ring.safely("frame.queue", func() {
			inspector.enqueue(func() { inspector.next.Frame(outbound) }, false)
		})
	})
}

// LlmCall implements instance.TurnRecorder.
func (inspector *RingInspector) LlmCall(event instance.LlmCallEvent) {
	inspector.ring.safely("llm_call", func() {
		event.Model = inspector.ring.sanitizeIdentifier(event.Model)
		view := LlmCall{
			Iteration:   event.Iteration,
			Model:       event.Model,
			DurationMs:  event.DurationMs,
			Usage:       event.Usage,
			NoUsageData: event.NoUsageData,
		}
		if event.TTFTms != nil {
			ttft := *event.TTFTms
			view.TTFTms = &ttft
		}
		inspector.ring.safely("llm_call.ring", func() { inspector.appendLlmCall(view) })
		inspector.ring.safely("llm_call.queue", func() {
			inspector.enqueue(func() { inspector.next.LlmCall(event) }, false)
		})
	})
}

// ServerTool implements instance.TurnRecorder.
func (inspector *RingInspector) ServerTool(event instance.ServerToolEvent) {
	inspector.ring.safely("server_tool", func() {
		event.Name = inspector.ring.sanitizeIdentifier(event.Name)
		view := ServerTool{Name: event.Name, DurationMs: event.DurationMs, IsError: event.IsError}
		inspector.ring.safely("server_tool.ring", func() { inspector.appendServerTool(view) })
		inspector.ring.safely("server_tool.queue", func() {
			inspector.enqueue(func() { inspector.next.ServerTool(event) }, false)
		})
	})
}

// Outcome implements instance.TurnRecorder. Only the first Outcome is kept;
// the contract says exactly one, so a second is a recorder bug, not data.
func (inspector *RingInspector) Outcome(event instance.OutcomeEvent) {
	inspector.ring.safely("outcome", func() {
		event.ErrorCode = inspector.ring.sanitizeIdentifier(event.ErrorCode)
		event.ErrorDetail = truncatePayload(
			inspector.ring.options.Scrubber.Redact(event.ErrorDetail),
			inspector.capture.MaxPayloadBytes,
		)
		view := Outcome{
			Outcome:     event.Outcome,
			ErrorCode:   event.ErrorCode,
			ErrorDetail: event.ErrorDetail,
			DurationMs:  event.DurationMs,
			LlmCalls:    event.LlmCalls,
			Usage:       event.Usage,
		}
		inspector.ring.safely("outcome.ring", func() { inspector.finish(view) })
		inspector.ring.safely("outcome.queue", func() {
			inspector.enqueue(func() { inspector.next.Outcome(event) }, false)
		})
	})
}

// captureFrame applies the DEV-4/D8 capture policy to one frame and returns
// both the ring view and the event forwarded to the persistence leg.
func (inspector *RingInspector) captureFrame(event instance.FrameEvent) (Frame, instance.FrameEvent) {
	at := event.At
	if at.IsZero() {
		at = inspector.ring.options.Clock()
	}
	original := event.Payload
	payload := inspector.ring.options.Scrubber.Redact(original)
	payload = truncatePayload(payload, inspector.capture.MaxPayloadBytes)
	view := Frame{
		At:        at.UTC(),
		Type:      observability.SanitizeIdentifier(event.Type),
		Size:      len(original),
		Delivered: event.Delivered,
	}
	if inspector.capture.payloadsOff() {
		payload = ""
	} else {
		view.Payload = payload
	}
	outbound := event
	outbound.At = at
	outbound.Type = view.Type
	outbound.Payload = payload
	return view, outbound
}

// appendFrame pushes one frame into the request's bounded timeline.
func (inspector *RingInspector) appendFrame(view Frame) {
	entry := inspector.entry.Load()
	if entry == nil {
		return
	}
	ring := inspector.ring
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if len(entry.Frames) >= ring.options.FrameLimit {
		copy(entry.Frames, entry.Frames[1:])
		entry.Frames = entry.Frames[:len(entry.Frames)-1]
		entry.DroppedFrames++
	}
	entry.Frames = append(entry.Frames, view)
}

// appendLlmCall records one LLM call.
func (inspector *RingInspector) appendLlmCall(view LlmCall) {
	entry := inspector.entry.Load()
	if entry == nil {
		return
	}
	ring := inspector.ring
	ring.mu.Lock()
	defer ring.mu.Unlock()
	entry.LlmCalls = append(entry.LlmCalls, view)
}

// appendServerTool records one server tool.
func (inspector *RingInspector) appendServerTool(view ServerTool) {
	entry := inspector.entry.Load()
	if entry == nil {
		return
	}
	ring := inspector.ring
	ring.mu.Lock()
	defer ring.mu.Unlock()
	entry.ServerTools = append(entry.ServerTools, view)
}

// finish records the terminal outcome once.
func (inspector *RingInspector) finish(view Outcome) {
	entry := inspector.entry.Load()
	if entry == nil {
		return
	}
	ring := inspector.ring
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if entry.finished {
		return
	}
	entry.finished = true
	outcome := view
	entry.Outcome = &outcome
}

// enqueue hands one persistence call to the shared bounded queue. It never
// blocks on the consumer. first marks the request's RequestReceived event, the
// boundary a queue drop uses to discard the request as a unit.
func (inspector *RingInspector) enqueue(call func(), first bool) {
	inspector.ring.queue.enqueue(queueEntry{
		key:     inspector.key,
		first:   first,
		dropped: &inspector.dropped,
		call:    call,
	})
}

// ---------------------------------------------------------------------
// Bounded persistence queue (D20)
// ---------------------------------------------------------------------

// eventQueue is a mutex-guarded FIFO with drop-OLDEST overflow. A buffered
// channel cannot express drop-oldest without racing senders, and a condition
// variable lets Close stop the worker without a hard-coded poll.
//
// Drop granularity is the request start, not the event: entries carry the
// request they belong to, and evicting a request's RequestReceived discards
// every remaining queued entry of that request and increments
// goatuin_inspector_dropped_total once. The rest of the request is then
// suppressed instead of no-oping silently against a row that will never
// exist. Evictions of later events keep the per-event accounting (the row
// already exists; dropping a frame cannot be undone).
type eventQueue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	entries []queueEntry
	head    int
	size    int
	closed  bool

	metrics *observability.Metrics
	logger  *slog.Logger
}

// queueEntry is one queued persistence call with its request identity. dropped
// is shared by every entry of one request and is set when the queue discards
// it, so later events are skipped at enqueue time.
type queueEntry struct {
	key     uint64
	first   bool
	dropped *atomic.Bool
	call    func()
}

// newEventQueue builds the queue and starts its single consumer, which keeps
// per-request event order.
func newEventQueue(capacity int, metrics *observability.Metrics, logger *slog.Logger) *eventQueue {
	if capacity <= 0 {
		capacity = DefaultQueueSize
	}
	queue := &eventQueue{
		entries: make([]queueEntry, capacity),
		metrics: metrics,
		logger:  logger,
	}
	queue.cond = sync.NewCond(&queue.mu)
	go queue.run()
	return queue
}

// enqueue appends one call. When the queue is full the OLDEST request is
// discarded (D20) and goatuin_inspector_dropped_total increments once for it:
// the newest records are the ones an operator debugging right now needs.
func (queue *eventQueue) enqueue(entry queueEntry) {
	if entry.call == nil {
		return
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.closed || (entry.dropped != nil && entry.dropped.Load()) {
		return
	}
	if queue.size == len(queue.entries) {
		evicted := queue.entries[queue.head]
		queue.entries[queue.head] = queueEntry{}
		queue.head = (queue.head + 1) % len(queue.entries)
		queue.size--
		queue.metrics.ObserveInspectorDrop()
		if evicted.first && evicted.dropped != nil {
			// The request start was evicted: discard the rest of the request
			// and stop accepting its later events. The whole request counts as
			// the one drop just recorded.
			evicted.dropped.Store(true)
			queue.purgeLocked(evicted.key)
			if entry.key == evicted.key {
				// The arriving event belongs to the request just dropped.
				queue.metrics.SetInspectorQueueDepth(int64(queue.size))
				return
			}
		}
	}
	queue.entries[(queue.head+queue.size)%len(queue.entries)] = entry
	queue.size++
	queue.metrics.SetInspectorQueueDepth(int64(queue.size))
	queue.cond.Signal()
}

// purgeLocked removes every queued entry of one request, compacting the ring
// in place, and releases the discarded closures. The queue lock must be held.
func (queue *eventQueue) purgeLocked(key uint64) {
	oldSize := queue.size
	kept := 0
	for index := 0; index < oldSize; index++ {
		position := (queue.head + index) % len(queue.entries)
		entry := queue.entries[position]
		if entry.key == key {
			queue.entries[position] = queueEntry{}
			continue
		}
		queue.entries[(queue.head+kept)%len(queue.entries)] = entry
		kept++
	}
	for index := kept; index < oldSize; index++ {
		queue.entries[(queue.head+index)%len(queue.entries)] = queueEntry{}
	}
	queue.size = kept
}

// run is the single consumer. It drains what is buffered after Close and then
// exits; Close never waits on it.
func (queue *eventQueue) run() {
	for {
		queue.mu.Lock()
		for queue.size == 0 && !queue.closed {
			queue.cond.Wait()
		}
		if queue.size == 0 {
			queue.mu.Unlock()
			return
		}
		entry := queue.entries[queue.head]
		queue.entries[queue.head] = queueEntry{}
		queue.head = (queue.head + 1) % len(queue.entries)
		queue.size--
		queue.metrics.SetInspectorQueueDepth(int64(queue.size))
		queue.mu.Unlock()

		runSafely(entry.call, queue.logger)
	}
}

// close stops accepting calls and wakes the worker.
func (queue *eventQueue) close() {
	queue.mu.Lock()
	queue.closed = true
	queue.cond.Broadcast()
	queue.mu.Unlock()
}

// depth reports the current queue depth.
func (queue *eventQueue) depth() int {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	return queue.size
}

// runSafely invokes one persistence call with panic recovery: a broken store or
// recorder must never take the turn (or the worker) down.
func runSafely(call func(), logger *slog.Logger) {
	defer func() {
		if recovered := recover(); recovered != nil && logger != nil {
			logger.Error("inspector persistence call panicked")
		}
	}()
	call()
}

// truncatePayload cuts value to at most max bytes on a UTF-8 boundary, marking
// the cut. max <= 0 keeps the value unchanged.
func truncatePayload(value string, max int) string {
	if max <= 0 || len(value) <= max {
		return value
	}
	if max <= len(truncationMarker) {
		return truncationMarker[:max]
	}
	cut := max - len(truncationMarker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + truncationMarker
}
