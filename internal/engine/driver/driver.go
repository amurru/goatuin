// This file is the goroutine turn engine (blueprint P1-06): it executes the
// loop FSM's dispatches in order, spawns one effect per batch (an LLM call or a
// set of parallel server tools), and feeds the decoded outcomes back into the
// loop. The driver goroutine is the only goroutine that touches the sink or the
// recorder, so wire framing stays ordered without extra locking. The
// per-call HTTP pipeline lives in pipeline.go.

package driver

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/loop"
	"github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/provider/transport"
)

const (
	// defaultTotalTimeout caps one upstream attempt, start to finish. A long
	// but healthy generation stays under it; a stalled stream is the
	// inactivity watchdog's job. Retries get a fresh budget per attempt
	// (P1-08), so a turn can outlast this by its retry count plus backoff.
	defaultTotalTimeout = 300 * time.Second
	// defaultInactivityTimeout is the longest the driver waits for anything
	// to arrive from an upstream chunk to a tool completion. On expiry the
	// in-flight work is cut off and the turn fails through the loop.
	defaultInactivityTimeout = 60 * time.Second
)

// Driver is the production Runner. It holds the shared, guarded HTTP client
// and the per-call timing policy; per-turn state lives in a fresh runner.
type Driver struct {
	client            *http.Client
	totalTimeout      time.Duration
	inactivityTimeout time.Duration
	keepaliveInterval time.Duration
	keepaliveWrite    func()
	now               func() time.Time
	usageProvider     usage.Provider
	// retry* define the pre-stream retry policy (see retry.go). The per-turn
	// Context can override the budget and the attempt timeout; backoff
	// parameters are driver-wide (tests shorten them).
	retries   int
	retryBase time.Duration
	retryCap  time.Duration
	jitter    func() float64
	sleep     func(context.Context, time.Duration) error
	// attemptLog receives one event per pre-stream attempt; a per-turn
	// Context.AttemptLog overrides it.
	attemptLog func(AttemptEvent)
	// observers is the bounded, best-effort dispatcher for observer callbacks
	// and the attempt hook. It is created lazily so a Driver that never emits
	// allocates nothing.
	observerOnce sync.Once
	observers    *observerDispatcher
}

// Option customizes a Driver.
type Option func(*Driver)

// WithTotalTimeout overrides the default per-attempt total timeout (300s).
// Values <= 0 keep the default. A per-turn driver.Context.TimeoutSeconds wins
// over this option; the timeout applies to each upstream attempt, so a turn
// with retries can outlast it by (retries + 1) attempts plus backoff.
func WithTotalTimeout(timeout time.Duration) Option {
	return func(driver *Driver) {
		if timeout > 0 {
			driver.totalTimeout = timeout
		}
	}
}

// WithRetryBackoff overrides the pre-stream retry backoff base and cap
// (defaults 500ms and 8s). Values <= 0 keep the default. It exists for tests
// and operators tuning the process; the retry budget stays per-model.
func WithRetryBackoff(base, maximum time.Duration) Option {
	return func(driver *Driver) {
		if base > 0 {
			driver.retryBase = base
		}
		if maximum > 0 {
			driver.retryCap = maximum
		}
	}
}

// WithInactivityTimeout overrides the inactivity watchdog (default 60s).
// Values <= 0 keep the default.
func WithInactivityTimeout(timeout time.Duration) Option {
	return func(driver *Driver) {
		if timeout > 0 {
			driver.inactivityTimeout = timeout
		}
	}
}

// WithKeepalive installs the P1-07 idle hook. While the turn is active the
// driver invokes write every interval; write decides whether an SSE comment is
// due (it owns the "no bytes written for N seconds" state) and performs the
// write through the same serialized sink. Keepalive ticks deliberately never
// reset the inactivity watchdog: the watchdog is armed on upstream chunks and
// tool completions only.
//
// A non-nil write is the test/custom seam: the driver simply calls it on each
// tick. A nil write selects the production sink-driven policy (keepalive.go):
// the per-turn sink owns the last-write clock and performs the byte-exact
// comment write. A non-positive interval disables the hook.
func WithKeepalive(interval time.Duration, write func()) Option {
	return func(driver *Driver) {
		if interval > 0 {
			driver.keepaliveInterval = interval
			driver.keepaliveWrite = write
		}
	}
}

// WithKeepaliveSeconds installs the sink-driven keepalive policy at the
// operator's configured cadence (config.Config.KeepaliveSeconds). It exists so
// the P1-11/cmd wiring, which owns Driver construction, can pass the resolved
// value through without knowing about the sink: the per-turn sink supplies the
// write path. A non-positive value disables the hook.
func WithKeepaliveSeconds(seconds int) Option {
	return func(driver *Driver) {
		if seconds > 0 {
			driver.keepaliveInterval = time.Duration(seconds) * time.Second
			driver.keepaliveWrite = nil
		}
	}
}

// WithClock overrides the wall clock used for recorder timestamps and
// durations. It exists for deterministic tests.
func WithClock(now func() time.Time) Option {
	return func(driver *Driver) {
		if now != nil {
			driver.now = now
		}
	}
}

// WithUsageProvider overrides the usage-normalization convention applied to
// stream reports. The default is OpenAI-compatible, which covers every P1
// chat-completions backend. A Context-level override wins.
func WithUsageProvider(usageProvider usage.Provider) Option {
	return func(driver *Driver) {
		driver.usageProvider = usageProvider
	}
}

// WithAttemptLog installs the process-wide per-attempt hook. The driver calls
// it once per pre-stream upstream attempt (retriable or terminal, including the
// final one) with the iteration, the 1-based attempt number, the short status
// class/detail, and whether a retry is allowed. A per-turn Context.AttemptLog
// wins over this option. The hook is best-effort: it runs off the turn
// goroutine and can never fail or delay a turn.
func WithAttemptLog(hook func(AttemptEvent)) Option {
	return func(driver *Driver) {
		driver.attemptLog = hook
	}
}

// New builds the driver around one shared HTTP client. A nil client means the
// P1-12 guarded client (dial-time egress guard, no redirects, no environment
// proxies). An injected client with no redirect policy is wrapped with
// http.ErrUseLastResponse for the same reason: a redirect must never change
// the dial target, and the driver itself never retries.
func New(client *http.Client, options ...Option) *Driver {
	if client == nil {
		client = transport.NewClient(nil)
	} else if client.CheckRedirect == nil {
		clone := *client
		clone.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &clone
	}

	driver := &Driver{
		client:            client,
		totalTimeout:      defaultTotalTimeout,
		inactivityTimeout: defaultInactivityTimeout,
		now:               time.Now,
		usageProvider:     usage.OpenAICompatible,
		retries:           defaultRetries,
		retryBase:         defaultRetryBase,
		retryCap:          defaultRetryCap,
		jitter:            randomJitter,
		sleep:             sleepContext,
	}
	for _, option := range options {
		if option != nil {
			option(driver)
		}
	}
	return driver
}

var _ Runner = (*Driver)(nil)

// Run executes one turn. The request context is treated as a liveness signal,
// not as a cancellation signal for the upstream call: a client disconnect
// mutes the wire and tells the loop once, while the in-flight generation keeps
// draining so its usage still accrues. Call cleanup cancels any work the turn
// abandoned.
func (d *Driver) Run(ctx context.Context, in Context, sink EventSink) Outcome {
	if sink == nil {
		sink = nopSink{}
	}

	recorder := in.Recorder
	if recorder == nil {
		recorder = instance.NullRecorder{}
	}
	observer := in.Observer
	if observer == nil {
		observer = instance.NullObserver{}
	}
	usageProvider := d.usageProvider
	if in.UsageProvider != nil {
		usageProvider = *in.UsageProvider
	}
	attemptLog := d.attemptLog
	if in.AttemptLog != nil {
		attemptLog = in.AttemptLog
	}
	// Per-turn cadence: the controller resolves keepalive_seconds from the
	// captured config, so a reload takes effect on the next turn (D22).
	keepaliveEvery := d.keepaliveCadence(in)

	runner := &turnRunner{
		driver:         d,
		in:             in,
		sink:           sink,
		recorder:       recorder,
		observer:       observer,
		usageProvider:  usageProvider,
		attemptLog:     attemptLog,
		ctx:            ctx,
		ctxDone:        ctx.Done(),
		root:           context.WithoutCancel(ctx),
		started:        d.now(),
		keepaliveEvery: keepaliveEvery,
		keepalive:      d.newKeepaliveFor(sink, keepaliveEvery),
	}
	defer runner.cleanup()

	conversation := make([]loop.LoopMessage, len(in.Messages))
	for index, message := range in.Messages {
		conversation[index] = loop.Inherited{Role: loopRole(message.Role)}
	}

	state, dispatch := loop.Start(in.SessionID, conversation, in.IsServerTool)
	state, loopOutcome := runner.drive(state, dispatch)
	duration := d.now().Sub(runner.started)

	outcome := buildOutcome(state, loopOutcome, duration, runner.llmCalls)
	usageAccrued := outcome.Usage
	d.emit(observer, func() {
		observer.TurnCompleted(outcome.Outcome, runner.llmCalls, duration, usageAccrued)
	})
	return outcome
}

// turnRunner is one turn's mutable state. Everything except the pipeline and
// tool goroutines is touched only by the Run goroutine.
type turnRunner struct {
	driver        *Driver
	in            Context
	sink          EventSink
	recorder      instance.TurnRecorder
	observer      instance.Observer
	usageProvider usage.Provider
	attemptLog    func(AttemptEvent)

	// ctx is the request context (liveness only); root deliberately ignores
	// its cancellation so a drained generation can finish.
	ctx     context.Context
	ctxDone <-chan struct{}
	root    context.Context
	started time.Time

	disconnected bool
	notified     bool
	llmCalls     int

	effect  *activeEffect
	pending []stream.StreamEvent
	elapsed int

	watchdog  *time.Timer
	keepTimer *time.Timer
	keepalive *Keepalive
	// keepaliveEvery is this turn's resolved cadence (Context override or the
	// Driver default); zero disables the policy.
	keepaliveEvery time.Duration

	callStart     time.Time
	callIteration int
	callTTFT      *time.Duration
	turnTTFT      *time.Duration
}

type effectKind int

const (
	effectNone effectKind = iota
	effectLlm
	effectTools
)

// activeEffect is the one batch of async work currently in flight.
type activeEffect struct {
	kind     effectKind
	streamCh chan streamBatch
	toolCh   chan toolCompletion
	cancel   context.CancelFunc
	tools    []outstandingTool
}

type outstandingTool struct {
	id      string
	name    string
	started time.Time
	cancel  context.CancelFunc
}

// toolCompletion is one finished (or synthesized) server tool.
type toolCompletion struct {
	result   turn.ToolResult
	duration time.Duration
}

// streamBatch is one upstream transport chunk's decoded events. Keeping one
// batch per chunk lets the watchdog reset once per chunk, mirroring the
// reference receive loop (and keeping upstream heartbeats effective).
type streamBatch struct {
	events  []stream.StreamEvent
	elapsed time.Duration
}

// drive executes dispatches until the loop terminates.
func (r *turnRunner) drive(state loop.State, dispatch loop.Dispatch) (loop.State, loop.Outcome) {
	for {
		switch current := dispatch.(type) {
		case loop.Terminal:
			r.runSends(state, current.Sends)
			return state, current.Outcome

		case loop.AwaitEvent:
			r.runSends(state, current.Sends)
			if nextState, nextDispatch, done := r.applyDisconnect(state); done {
				return nextState, terminalOutcome(nextDispatch, nextState)
			} else {
				state = nextState
			}
			r.startTrigger(current.Trigger)
			state, dispatch = r.await(state)

		case loop.AwaitInput:
			r.runSends(state, current.Sends)
			if nextState, nextDispatch, done := r.applyDisconnect(state); done {
				return nextState, terminalOutcome(nextDispatch, nextState)
			} else {
				state = nextState
			}
			state, dispatch = r.await(state)

		default:
			return state, outcomeFromState(state)
		}
	}
}

// await waits for one upstream or tool event and feeds it to the loop. It
// returns only when the loop issues a dispatch other than AwaitInput (or when a
// disconnect terminates the turn); intermediate AwaitInput sends run here so
// the batch keeps its order.
func (r *turnRunner) await(state loop.State) (loop.State, loop.Dispatch) {
	for {
		if nextState, nextDispatch, done := r.applyDisconnect(state); done {
			return nextState, nextDispatch
		} else {
			state = nextState
		}

		if len(r.pending) > 0 {
			event := r.pending[0]
			r.pending = r.pending[1:]
			r.observeStreamEvent(state.Iteration, event)
			var dispatch loop.Dispatch
			state, dispatch = r.step(state, loop.FromStream{Event: event, ElapsedMS: r.elapsed})
			if awaitInput, ok := dispatch.(loop.AwaitInput); ok {
				r.runSends(state, awaitInput.Sends)
				continue
			}
			return state, dispatch
		}

		if r.effect == nil || r.effect.kind == effectNone {
			// Waiting with no effect in flight is a driver bug; fail the turn
			// rather than wait forever, as the reference does.
			return r.feedFailure(state, stream.StreamCrashed{})
		}

		r.ensureWatchdog()
		r.ensureKeepalive()

		var streamCh <-chan streamBatch
		var toolCh <-chan toolCompletion
		if r.effect.kind == effectLlm {
			streamCh = r.effect.streamCh
		} else {
			toolCh = r.effect.toolCh
		}

		var watchdogC <-chan time.Time
		if r.watchdog != nil {
			watchdogC = r.watchdog.C
		}
		var keepaliveC <-chan time.Time
		if r.keepTimer != nil {
			keepaliveC = r.keepTimer.C
		}

		select {
		case batch, ok := <-streamCh:
			if !ok {
				r.cancelEffect()
				return r.feedFailure(state, stream.TransportFailed{
					Detail: "the LLM stream ended before the response completed",
				})
			}
			r.resetWatchdog()
			r.pending = batch.events
			r.elapsed = int(batch.elapsed.Milliseconds())

		case done := <-toolCh:
			r.resetWatchdog()
			if !r.removeOutstanding(done.result.ID) {
				// A late completion for a tool the deadline already resolved.
				continue
			}
			r.emitServerTool(done)
			var dispatch loop.Dispatch
			state, dispatch = r.step(state, loop.ToolCompleted{
				Result:     done.result,
				DurationMS: int(done.duration.Milliseconds()),
			})
			if awaitInput, ok := dispatch.(loop.AwaitInput); ok {
				r.runSends(state, awaitInput.Sends)
				continue
			}
			return state, dispatch

		case <-keepaliveC:
			if r.keepalive != nil {
				r.keepalive.Tick()
			} else if r.driver.keepaliveWrite != nil {
				r.driver.keepaliveWrite()
			}
			if r.keepTimer != nil {
				r.keepTimer.Reset(r.keepaliveEvery)
			}

		case <-r.ctxDone:
			r.ctxDone = nil
			r.disconnected = true
			// applyDisconnect at the top of the loop tells the loop once.

		case <-watchdogC:
			return r.handleDeadline(state)
		}
	}
}

// startTrigger launches the one effect a dispatch asked for.
func (r *turnRunner) startTrigger(trigger loop.Trigger) {
	r.cancelEffect()

	switch current := trigger.(type) {
	case loop.CallLlm:
		r.startLlmCall(current)
	case loop.ExecuteServerTools:
		r.startServerTools(current)
	}
}

func (r *turnRunner) startLlmCall(trigger loop.CallLlm) {
	r.llmCalls++
	r.callStart = r.driver.now()
	r.callIteration = trigger.Iteration
	r.callTTFT = nil

	model := ""
	if r.in.Provider != nil {
		model = r.in.Provider.Model()
	}
	r.driver.emit(r.observer, func() {
		r.observer.LlmCallStarted(trigger.Iteration, model)
	})

	callContext, cancel := r.callContext()
	effect := &activeEffect{
		kind:     effectLlm,
		streamCh: make(chan streamBatch, 16),
		cancel:   cancel,
	}
	r.effect = effect

	messages := conversationMessages(r.in.Messages, trigger.Conversation)
	request := provider.ChatRequest{
		System:      r.in.System,
		Messages:    messages,
		TurnContext: r.in.TurnContext,
		Tools:       r.in.Tools,
		Temperature: r.in.Temperature,
		MaxTokens:   r.in.MaxTokens,
	}
	policy := r.driver.retryPolicy(r.in)
	go r.driver.runPipeline(callContext, r.in.Provider, request, r.usageProvider, policy, trigger.Iteration, r.attemptLog, effect.streamCh)
	r.resetWatchdog()
}

func (r *turnRunner) startServerTools(trigger loop.ExecuteServerTools) {
	toolContext, cancel := context.WithCancel(r.root)
	effect := &activeEffect{
		kind:   effectTools,
		toolCh: make(chan toolCompletion, len(trigger.Calls)),
		cancel: cancel,
	}
	for _, call := range trigger.Calls {
		callContext, callCancel := context.WithCancel(toolContext)
		effect.tools = append(effect.tools, outstandingTool{
			id:      call.ID,
			name:    call.Name,
			started: r.driver.now(),
			cancel:  callCancel,
		})
		go r.executeTool(callContext, effect.toolCh, call)
	}
	r.effect = effect
	r.resetWatchdog()
}

// executeTool runs one server tool in its own goroutine and reports the result
// with its duration. A panicking executor becomes an error result; it never
// takes the turn down.
func (r *turnRunner) executeTool(ctx context.Context, out chan<- toolCompletion, call turn.ToolCall) {
	started := r.driver.now()
	result := turn.ToolResult{ID: call.ID, Name: call.Name}
	if r.in.ExecuteTool != nil {
		func() {
			defer func() {
				if recover() != nil {
					result.Result = "Tool execution failed"
					result.IsError = true
				}
			}()
			result = r.in.ExecuteTool(ctx, call)
		}()
	} else {
		result.Result = "Tool execution failed"
		result.IsError = true
	}
	if result.ID == "" {
		result.ID = call.ID
	}
	if result.Name == "" {
		result.Name = call.Name
	}
	select {
	case out <- toolCompletion{result: result, duration: r.driver.now().Sub(started)}:
	case <-ctx.Done():
	}
}

// removeOutstanding consumes one tool's deadline bookkeeping. A late real
// completion after the deadline already synthesized a timeout is ignored.
func (r *turnRunner) removeOutstanding(id string) bool {
	if r.effect == nil {
		return false
	}
	for index, tool := range r.effect.tools {
		if tool.id != id {
			continue
		}
		r.effect.tools = append(r.effect.tools[:index], r.effect.tools[index+1:]...)
		return true
	}
	return false
}

// handleDeadline turns an inactivity expiry into the same loop events a real
// failure would produce.
func (r *turnRunner) handleDeadline(state loop.State) (loop.State, loop.Dispatch) {
	if state.Stream == loop.Connecting || state.Stream == loop.Streaming {
		detail := inactivityMessage(r.driver.inactivityTimeout)
		r.cancelEffect()
		return r.feedFailure(state, stream.TransportFailed{Detail: detail})
	}

	if r.effect == nil || len(r.effect.tools) == 0 {
		r.cancelEffect()
		return r.feedFailure(state, stream.StreamCrashed{})
	}

	// The stream resolved, so the wait was on tools: complete every
	// outstanding tool with an error result and let the loop's completion
	// predicate end the iteration.
	for r.effect != nil && len(r.effect.tools) > 0 {
		outstanding := r.effect.tools[0]
		r.effect.tools = r.effect.tools[1:]
		if outstanding.cancel != nil {
			outstanding.cancel()
		}
		result := turn.ToolResult{
			ID:      outstanding.id,
			Name:    outstanding.name,
			Result:  "Tool execution timeout",
			IsError: true,
		}
		duration := r.driver.now().Sub(outstanding.started)
		r.emitServerTool(toolCompletion{result: result, duration: duration})

		var dispatch loop.Dispatch
		state, dispatch = r.step(state, loop.ToolCompleted{
			Result:     result,
			DurationMS: int(duration.Milliseconds()),
		})
		if awaitInput, ok := dispatch.(loop.AwaitInput); ok {
			r.runSends(state, awaitInput.Sends)
			continue
		}
		return state, dispatch
	}

	// The loop remained active with nothing outstanding: a driver invariant
	// broke, so fail rather than wait forever.
	r.cancelEffect()
	return r.feedFailure(state, stream.StreamCrashed{})
}

// inactivityMessage mirrors the reference's "<seconds>s" wording (60s, not
// Go's "1m0s") while keeping sub-second test timeouts readable.
func inactivityMessage(timeout time.Duration) string {
	if timeout >= time.Second && timeout%time.Second == 0 {
		return fmt.Sprintf("no activity from the LLM stream within %ds", int64(timeout/time.Second))
	}
	return "no activity from the LLM stream within " + timeout.String()
}

// callContext scopes one LLM call's pipeline to the turn. The per-attempt
// total timeout is applied inside the pipeline (retry.go), so each retry gets
// its own timeout_seconds budget instead of sharing one aggregate deadline.
func (r *turnRunner) callContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(r.root)
}

// retryPolicy resolves the turn's timing policy: the per-model attempt timeout
// and retry budget from the Context when present, driver defaults otherwise.
func (d *Driver) retryPolicy(in Context) retryPolicy {
	timeout := d.totalTimeout
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}
	retries := d.retries
	if in.Retries != nil {
		retries = *in.Retries
		if retries < 0 {
			retries = 0
		}
	}
	return retryPolicy{
		timeout: timeout,
		retries: retries,
		base:    d.retryBase,
		cap:     d.retryCap,
		jitter:  d.jitter,
	}
}

// feedFailure synthesizes a provider failure and feeds it to the loop.
func (r *turnRunner) feedFailure(state loop.State, err stream.ProviderError) (loop.State, loop.Dispatch) {
	r.observeFailure(r.callIteration, err, nil, r.callElapsed())
	state, dispatch := r.step(state, loop.FromStream{
		Event:     stream.StreamFailedEvent{Error: err},
		ElapsedMS: int(r.callElapsed().Milliseconds()),
	})
	return state, dispatch
}

// applyDisconnect tells the loop once about a dead client. It reports done
// when the resulting dispatch is terminal; a mid-stream disconnect yields
// AwaitInput and the driver keeps draining.
func (r *turnRunner) applyDisconnect(state loop.State) (loop.State, loop.Dispatch, bool) {
	if !r.pendingDisconnect() {
		return state, nil, false
	}
	state, dispatch := r.step(state, loop.ClientDisconnected{})
	if awaitInput, ok := dispatch.(loop.AwaitInput); ok {
		r.runSends(state, awaitInput.Sends)
		return state, dispatch, false
	}
	return state, dispatch, true
}

func (r *turnRunner) pendingDisconnect() bool {
	r.noteDisconnect()
	return r.disconnected && !r.notified
}

func (r *turnRunner) noteDisconnect() {
	if r.disconnected {
		return
	}
	if r.ctx.Err() != nil {
		r.disconnected = true
		// Stop selecting on the permanently closed channel.
		r.ctxDone = nil
		return
	}
	if reporter, ok := r.sink.(DisconnectReportingSink); ok && reporter.Disconnected() {
		r.disconnected = true
	}
}

func (r *turnRunner) step(state loop.State, event loop.Event) (loop.State, loop.Dispatch) {
	if _, ok := event.(loop.ClientDisconnected); ok {
		r.notified = true
	}
	return loop.Transition(state, event)
}

// ---------------------------------------------------------------------
// Sends: the only code path that touches the sink.
// ---------------------------------------------------------------------

// runSends executes a dispatch's commands in order. Wire-facing commands are
// suppressed once the client is known to be gone; host-facing ones still run.
// Muted wire commands are recorded here so a cancelled turn keeps a complete
// timeline; delivered writes are recorded by the sink when it implements
// FrameRecordingSink, and by the driver otherwise.
func (r *turnRunner) runSends(state loop.State, commands []loop.Command) {
	_, sinkRecordsFrames := r.sink.(FrameRecordingSink)
	for _, command := range commands {
		r.noteDisconnect()
		delivered := state.ClientConnected && !r.disconnected

		switch current := command.(type) {
		case loop.SendTextDelta:
			if delivered {
				r.sink.SendText(current.Text)
			}
			r.recordFrame("text", delivered, sinkRecordsFrames)

		case loop.SendToolCalls:
			for _, call := range current.Calls {
				if delivered {
					r.sink.SendToolCall(call)
				}
				r.recordFrame("tool_call", delivered, sinkRecordsFrames)
			}

		case loop.SendToolResults:
			if delivered {
				if r.in.StoreToolResult != nil {
					for _, result := range current.Results {
						_ = r.in.StoreToolResult(result)
					}
				}
				r.sink.SendToolResults(current.Results)
			}
			for range current.Results {
				r.recordFrame("tool_result", delivered, sinkRecordsFrames)
			}

		case loop.SendStatus:
			if delivered {
				r.sink.SendStatus(current.Status.String())
			}
			r.recordFrame("status", delivered, sinkRecordsFrames)

		case loop.SendDone:
			if delivered {
				r.sink.SendDone(current.Usage)
			}
			r.recordFrame("done", delivered, sinkRecordsFrames)

		case loop.SendError:
			if delivered {
				r.sink.SendError(current.Message, current.Code)
			}
			r.recordFrame("error", delivered, sinkRecordsFrames)

		case loop.SendReasoningDelta:
			// No wire event exists for reasoning deltas.
		case loop.SendToolCallStarted:
			// No wire event exists for an in-progress tool call.

		case loop.WarnNoUsageData:
			r.driver.emit(r.observer, func() { r.observer.NoUsageData() })
			r.sink.HostEffect(HostEvent{Kind: "no_usage_data"})

		case loop.EmitTrace:
			r.sink.HostEffect(HostEvent{Kind: "trace", Payload: current.Event})
		}

		r.noteDisconnect()
	}
}

// recordFrame emits one inspector FrameEvent. With a frame-recording sink the
// driver only supplies the undelivered (muted) commands; payloads for muted
// frames stay empty because the sink owns the redaction and truncation policy.
func (r *turnRunner) recordFrame(frameType string, delivered, sinkRecordsFrames bool) {
	if sinkRecordsFrames && delivered {
		return
	}
	r.recorder.Frame(instance.FrameEvent{
		At:        r.driver.now(),
		Type:      frameType,
		Delivered: delivered,
	})
}

// ---------------------------------------------------------------------
// Observations: TTFT, throughput, failures (all best-effort).
// ---------------------------------------------------------------------

func (r *turnRunner) observeStreamEvent(iteration int, event stream.StreamEvent) {
	switch current := event.(type) {
	case stream.TextDelta:
		r.latchFirstToken(iteration)
	case stream.ReasoningDelta:
		r.latchFirstToken(iteration)
	case stream.ToolCallStarted:
		r.latchFirstToken(iteration)

	case stream.StreamFinished:
		duration := r.callElapsed()
		ttft := durationPointer(r.callTTFT)
		r.recordLlmCall(iteration, duration, current.Usage, current.NoUsageData)
		r.driver.emit(r.observer, func() {
			r.observer.LlmCallCompleted(iteration, duration, ttft, current.Usage.OutputTokens)
		})

	case stream.StreamFailedEvent:
		r.observeFailure(iteration, current.Error, current.PartialUsage, r.callElapsed())
	}
}

func (r *turnRunner) latchFirstToken(iteration int) {
	if r.callTTFT != nil {
		return
	}
	ttft := r.callElapsed()
	r.callTTFT = &ttft
	if r.turnTTFT == nil {
		turnTTFT := ttft
		r.turnTTFT = &turnTTFT
	}
	r.driver.emit(r.observer, func() { r.observer.LlmFirstToken(iteration, ttft) })
}

func (r *turnRunner) observeFailure(iteration int, err stream.ProviderError, partial *usage.Usage, duration time.Duration) {
	_, errorType := stream.Classify(err)
	detail, _ := stream.Detail(err)
	r.driver.emit(r.observer, func() {
		r.observer.LlmCallFailed(iteration, errorType, detail, duration)
	})

	callUsage := usage.Zero()
	noUsageData := true
	if partial != nil {
		callUsage = *partial
		noUsageData = false
	}
	r.recorder.LlmCall(instance.LlmCallEvent{
		Iteration:   iteration,
		Model:       r.callModel(),
		TTFTms:      durationPointerInt(r.callTTFT),
		DurationMs:  int(duration.Milliseconds()),
		Usage:       callUsage,
		NoUsageData: noUsageData,
	})
}

func (r *turnRunner) recordLlmCall(iteration int, duration time.Duration, callUsage usage.Usage, noUsageData bool) {
	r.recorder.LlmCall(instance.LlmCallEvent{
		Iteration:   iteration,
		Model:       r.callModel(),
		TTFTms:      durationPointerInt(r.callTTFT),
		DurationMs:  int(duration.Milliseconds()),
		Usage:       callUsage,
		NoUsageData: noUsageData,
	})
}

func (r *turnRunner) emitServerTool(done toolCompletion) {
	duration := done.duration
	r.driver.emit(r.observer, func() {
		r.observer.ServerToolCompleted(done.result.Name, duration, done.result.IsError)
	})
	r.recorder.ServerTool(instance.ServerToolEvent{
		Name:       done.result.Name,
		DurationMs: int(duration.Milliseconds()),
		IsError:    done.result.IsError,
	})
}

func (r *turnRunner) callModel() string {
	if r.in.Provider == nil {
		return ""
	}
	return r.in.Provider.Model()
}

func (r *turnRunner) callElapsed() time.Duration {
	if r.callStart.IsZero() {
		return 0
	}
	return r.driver.now().Sub(r.callStart)
}

// ---------------------------------------------------------------------
// Deadlines and keepalives are independent: upstream activity arms the
// watchdog; keepalive ticks never do.
// ---------------------------------------------------------------------

func (r *turnRunner) ensureWatchdog() {
	if r.watchdog == nil {
		r.watchdog = time.NewTimer(r.driver.inactivityTimeout)
	}
}

func (r *turnRunner) resetWatchdog() {
	if r.driver.inactivityTimeout <= 0 {
		return
	}
	if r.watchdog == nil {
		r.watchdog = time.NewTimer(r.driver.inactivityTimeout)
		return
	}
	if !r.watchdog.Stop() {
		select {
		case <-r.watchdog.C:
		default:
		}
	}
	r.watchdog.Reset(r.driver.inactivityTimeout)
}

func (r *turnRunner) ensureKeepalive() {
	if r.keepaliveEvery <= 0 {
		return
	}
	if r.keepalive == nil && r.driver.keepaliveWrite == nil {
		return
	}
	if r.keepTimer == nil {
		r.keepTimer = time.NewTimer(r.keepaliveEvery)
	}
}

// newKeepaliveFor selects the per-turn policy at the resolved cadence. An
// explicit write hook wins (the P1-06 test seam); otherwise a sink that can
// emit comments gets the production policy. A bare sink simply receives no
// keepalives.
func (d *Driver) newKeepaliveFor(sink EventSink, interval time.Duration) *Keepalive {
	if interval <= 0 || d.keepaliveWrite != nil {
		return nil
	}
	keepaliveSink, ok := sink.(KeepaliveSink)
	if !ok {
		return nil
	}
	return NewKeepalive(interval, keepaliveSink, d.now)
}

// keepaliveCadence resolves this turn's keepalive interval: the captured
// config's keepalive_seconds when the controller supplied one, else the
// Driver-level default. Zero disables the policy either way.
func (d *Driver) keepaliveCadence(in Context) time.Duration {
	if in.KeepaliveSeconds > 0 {
		return time.Duration(in.KeepaliveSeconds) * time.Second
	}
	return d.keepaliveInterval
}

func (r *turnRunner) cancelEffect() {
	if r.effect == nil {
		return
	}
	if r.effect.cancel != nil {
		r.effect.cancel()
	}
	for _, tool := range r.effect.tools {
		if tool.cancel != nil {
			tool.cancel()
		}
	}
	r.effect = nil
}

func (r *turnRunner) cleanup() {
	if r.watchdog != nil {
		r.watchdog.Stop()
	}
	if r.keepTimer != nil {
		r.keepTimer.Stop()
	}
	r.cancelEffect()
}

// ---------------------------------------------------------------------
// Conversation projection.
// ---------------------------------------------------------------------

func loopRole(role protocol.Role) loop.Role {
	switch role {
	case protocol.RoleUser:
		return loop.User
	case protocol.RoleAssistant:
		return loop.Assistant
	default:
		return loop.OtherRole
	}
}

// conversationMessages is the client transcript plus the exchanges the loop
// appended this turn. The loop's conversation is append-only and its inherited
// prefix corresponds one-to-one with the typed originals.
func conversationMessages(inherited []protocol.Message, conversation []loop.LoopMessage) []protocol.Message {
	messages := make([]protocol.Message, 0, len(inherited)+len(conversation))
	messages = append(messages, inherited...)

	for _, message := range conversation {
		switch current := message.(type) {
		case loop.Inherited:
			continue
		case loop.AssistantToolUse:
			blocks := make(protocol.Blocks, 0, len(current.ToolCalls)+1)
			if current.Text != "" {
				blocks = append(blocks, protocol.TextBlock(current.Text))
			}
			for _, call := range current.ToolCalls {
				blocks = append(blocks, protocol.ToolUse{
					ID:    call.ID,
					Name:  call.Name,
					Input: call.Input,
				})
			}
			messages = append(messages, protocol.Message{
				Role:    protocol.RoleAssistant,
				Content: blocks,
			})
		case loop.ToolResultMessage:
			messages = append(messages, protocol.Message{
				Role: protocol.RoleUser,
				Content: protocol.Blocks{protocol.ToolResult{
					ToolUseID: current.ToolCallID,
					Body:      protocol.Inline(current.Content),
					IsError:   false,
				}},
			})
		}
	}
	return messages
}

// ---------------------------------------------------------------------
// Outcome mapping.
// ---------------------------------------------------------------------

func buildOutcome(state loop.State, loopOutcome loop.Outcome, duration time.Duration, llmCalls int) Outcome {
	outcome := Outcome{
		Duration:  duration,
		LLMCalls:  llmCalls,
		Responses: state.Responses,
	}
	outcome.Outcome, outcome.ErrorCode = outcomeName(loopOutcome)
	outcome.Usage = outcomeUsage(loopOutcome)
	switch current := loopOutcome.(type) {
	case loop.Failed:
		if current.ErrorDetail != nil {
			outcome.ErrorDetail = *current.ErrorDetail
		}
	case loop.CreditExhausted:
		outcome.ErrorDetail = current.Detail
	}
	return outcome
}

func outcomeName(loopOutcome loop.Outcome) (name, code string) {
	switch current := loopOutcome.(type) {
	case loop.Success:
		return "success", ""
	case loop.PausedForClientTools:
		return "paused", ""
	case loop.Failed:
		return "failed", current.ErrorType
	case loop.Cancelled:
		return "cancelled", ""
	case loop.CreditExhausted:
		return "credit_exhausted", "usage_limit_exceeded"
	case loop.IterationsExhausted:
		return "max_tool_iterations", "generation_failed"
	default:
		return "success", ""
	}
}

func outcomeUsage(loopOutcome loop.Outcome) usage.Usage {
	switch current := loopOutcome.(type) {
	case loop.Success:
		return current.Usage
	case loop.PausedForClientTools:
		return current.Usage
	case loop.Failed:
		return current.Usage
	case loop.Cancelled:
		return current.Usage
	case loop.CreditExhausted:
		return current.Usage
	case loop.IterationsExhausted:
		return current.Usage
	default:
		return usage.Zero()
	}
}

// outcomeFromState is a defensive fallback for an unexpected dispatch type.
func outcomeFromState(state loop.State) loop.Outcome {
	if finished, ok := state.Status.(loop.Finished); ok {
		return finished.Outcome
	}
	return loop.Cancelled{Usage: state.AccumulatedUsage}
}

func terminalOutcome(dispatch loop.Dispatch, state loop.State) loop.Outcome {
	if terminal, ok := dispatch.(loop.Terminal); ok {
		return terminal.Outcome
	}
	return outcomeFromState(state)
}

// ---------------------------------------------------------------------
// Small helpers.
// ---------------------------------------------------------------------

func durationPointer(duration *time.Duration) *time.Duration {
	if duration == nil {
		return nil
	}
	value := *duration
	return &value
}

func durationPointerInt(duration *time.Duration) *int {
	if duration == nil {
		return nil
	}
	value := int(duration.Milliseconds())
	return &value
}

// Observer callbacks and the attempt hook are best-effort: they run off the
// turn goroutine with a bounded timeout, and a callback that overruns its
// budget is abandoned so a wedged observer neither delays a turn nor
// accumulates one goroutine per observation. A finite slot pool bounds how many
// callbacks may be in flight; once every slot is held by a wedged callback,
// later observations are dropped (the reference kills an over-budget observer).
const (
	observerConcurrency = 8
	observerEventTTL    = 5 * time.Second
)

type observerDispatcher struct {
	slots chan struct{}
	ttl   time.Duration
}

func newObserverDispatcher() *observerDispatcher {
	return &observerDispatcher{
		slots: make(chan struct{}, observerConcurrency),
		ttl:   observerEventTTL,
	}
}

// emit starts one callback without blocking. If the slot pool is full the
// observation is dropped; a slow callback holds its slot until it returns.
func (d *observerDispatcher) emit(call func()) {
	if call == nil {
		return
	}
	select {
	case d.slots <- struct{}{}:
	default:
		return
	}

	go func() {
		finished := make(chan struct{})
		go func() {
			defer func() {
				_ = recover()
				<-d.slots
				close(finished)
			}()
			call()
		}()

		timer := time.NewTimer(d.ttl)
		defer timer.Stop()
		select {
		case <-finished:
		case <-timer.C:
			// Abandon this observation: the callback keeps its slot until it
			// actually returns, so total accumulation stays bounded.
		}
	}()
}

func (d *Driver) observerDispatcher() *observerDispatcher {
	d.observerOnce.Do(func() {
		if d.observers == nil {
			d.observers = newObserverDispatcher()
		}
	})
	return d.observers
}

func (d *Driver) emit(observer instance.Observer, event func()) {
	if observer == nil || event == nil {
		return
	}
	d.observerDispatcher().emit(event)
}

// emitAttempt delivers one pre-stream attempt event to the per-turn or
// driver-wide hook. Like emit it is non-blocking and panic-isolated.
func (d *Driver) emitAttempt(hook func(AttemptEvent), event AttemptEvent) {
	if hook == nil {
		return
	}
	d.observerDispatcher().emit(func() { hook(event) })
}

// nopSink is the sink used when a caller supplies none.
type nopSink struct{}

func (nopSink) SendText(string)                   {}
func (nopSink) SendToolCall(turn.ToolCall)        {}
func (nopSink) SendToolResults([]turn.ToolResult) {}
func (nopSink) SendStatus(string)                 {}
func (nopSink) SendDone(usage.Usage)              {}
func (nopSink) SendError(string, string)          {}
func (nopSink) HostEffect(HostEvent)              {}
