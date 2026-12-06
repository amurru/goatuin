// One LLM call's HTTP pipeline: prepare, call, stream, decode, and emit loop
// events. This runs in its own goroutine so the driver's receive loop can wait
// on deadlines and keepalive ticks; it never touches the sink or the recorder.
// Retries happen here, before any event reaches the loop (see retry.go).

package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/provider"
)

const (
	// errorSnippetLimit bounds an upstream error body kept for the operator
	// record. Provider bodies never reach the client, but a huge HTML error
	// page must not fill the inspector either.
	errorSnippetLimit = 4 * 1024
	// readBufferSize is the chunk size handed to the incremental decoder.
	// Frames split across reads are buffered by the decoder.
	readBufferSize = 32 * 1024
)

// attemptKind classifies how one upstream attempt ended.
type attemptKind int

const (
	// attemptFinished means the stream reached a terminal event; the loop
	// owns the outcome and nothing more is sent.
	attemptFinished attemptKind = iota
	// attemptRetriable means the failure happened before any response body
	// bytes were consumed, so another attempt is allowed.
	attemptRetriable
	// attemptFatal means retrying cannot help: a request-build error, a
	// deterministic non-2xx status, or any failure after the stream started.
	attemptFatal
)

// attemptResult is one attempt's terminal state. status is the short
// class/detail reported to the attempt hook (never a response body); preStream
// reports whether the outcome was decided before any 2xx body bytes were
// consumed, which is exactly when the attempt hook may fire.
type attemptResult struct {
	kind       attemptKind
	detail     string
	status     string
	preStream  bool
	retryAfter time.Duration
}

// sendStreamBatch pushes one chunk's decoded events to the driver. A deferred
// non-blocking send comes first so a terminal failure is not discarded just
// because the call context expired at the same instant (a dead stream still
// needs to reach the loop); only a full buffer can block, and cancellation
// then releases it.
func sendStreamBatch(ctx context.Context, out chan<- streamBatch, batch streamBatch) bool {
	select {
	case out <- batch:
		return true
	default:
	}
	select {
	case out <- batch:
		return true
	case <-ctx.Done():
		return false
	}
}

func failureBatch(err stream.ProviderError) streamBatch {
	return streamBatch{events: []stream.StreamEvent{stream.StreamFailedEvent{Error: err}}}
}

// runPipeline executes one LLM call, including its pre-stream retries, and
// closes out when it ends. Every failure before or during the stream becomes a
// TransportFailed loop event; the loop alone turns that into a client-visible
// message. Only the final attempt's failure is surfaced.
func (d *Driver) runPipeline(
	ctx context.Context,
	llmProvider provider.Provider,
	request provider.ChatRequest,
	usageProvider usage.Provider,
	policy retryPolicy,
	iteration int,
	attemptLog func(AttemptEvent),
	out chan<- streamBatch,
) {
	defer close(out)

	if llmProvider == nil {
		sendStreamBatch(ctx, out, failureBatch(stream.TransportFailed{Detail: "no provider configured"}))
		return
	}

	attempts := policy.attempts()
	var lastDetail string
	for attempt := 0; attempt < attempts; attempt++ {
		result := d.runAttempt(ctx, llmProvider, request, usageProvider, policy.timeout, out)
		if result.preStream {
			d.emitAttempt(attemptLog, AttemptEvent{
				Iteration: iteration,
				Attempt:   attempt + 1,
				Status:    result.status,
				Retriable: result.kind == attemptRetriable,
			})
		}
		switch result.kind {
		case attemptFinished:
			return
		case attemptFatal:
			sendStreamBatch(ctx, out, failureBatch(stream.TransportFailed{Detail: result.detail}))
			return
		case attemptRetriable:
			lastDetail = result.detail
			if attempt == attempts-1 {
				break
			}
			wait := policy.wait(attempt, result.retryAfter)
			if err := d.waitBeforeRetry(ctx, wait, out); err != nil {
				// The call was cancelled while backing off; the driver is
				// unwinding, so surface the attempt that failed.
				sendStreamBatch(ctx, out, failureBatch(stream.TransportFailed{Detail: lastDetail}))
				return
			}
		}
	}
	sendStreamBatch(ctx, out, failureBatch(stream.TransportFailed{Detail: lastDetail}))
}

// runAttempt performs exactly one prepared, timed upstream request. Response
// bodies are consumed (for the operator snippet) before a retry decision, but
// nothing reaches the loop until a 2xx stream yields events.
func (d *Driver) runAttempt(
	ctx context.Context,
	llmProvider provider.Provider,
	request provider.ChatRequest,
	usageProvider usage.Provider,
	timeout time.Duration,
	out chan<- streamBatch,
) attemptResult {
	attemptCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		attemptCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	prepared, err := llmProvider.PrepareRequest(attemptCtx, request)
	if err != nil {
		status := err.Error()
		return attemptResult{kind: attemptFatal, detail: status, status: status, preStream: true}
	}

	response, err := d.client.Do(prepared)
	if err != nil {
		// A connection, dial-guard, or attempt-timeout failure: no response
		// bytes were consumed, so another attempt is allowed.
		status := transportErrorDetail(err)
		return attemptResult{kind: attemptRetriable, detail: status, status: status, preStream: true}
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode > 299 {
		// The short status is the hook's class/detail; detail keeps the
		// bounded body snippet for the final operator failure line only.
		status := shortStatus(response.StatusCode)
		detail := nonSuccessDetail(response)
		if retriableStatus(response.StatusCode) {
			return attemptResult{
				kind:       attemptRetriable,
				detail:     detail,
				status:     status,
				preStream:  true,
				retryAfter: parseRetryAfter(response.Header.Get("Retry-After")),
			}
		}
		return attemptResult{kind: attemptFatal, detail: detail, status: status, preStream: true}
	}

	return d.streamResponse(ctx, response, llmProvider.NewStreamDecoder(), usageProvider, out)
}

// streamResponse decodes one 2xx SSE body into loop events. The response
// headers are already consumed, so every failure here is mid-stream and
// terminal: the client may have received frames and a retry would duplicate
// them.
func (d *Driver) streamResponse(
	ctx context.Context,
	response *http.Response,
	decoder provider.StreamDecoder,
	usageProvider usage.Provider,
	out chan<- streamBatch,
) attemptResult {
	fsm := stream.NewStream(usageProvider)
	buffer := make([]byte, readBufferSize)

	for {
		read, readErr := response.Body.Read(buffer)
		if read > 0 {
			adapterEvents, decodeErr := decoder.Push(buffer[:read])
			if decodeErr != nil {
				return attemptResult{kind: attemptFatal, detail: decodeErr.Error()}
			}

			events := make([]stream.StreamEvent, 0, len(adapterEvents))
			for _, adapterEvent := range adapterEvents {
				var produced []stream.StreamEvent
				fsm, produced = fsm.Update(adapterEvent)
				events = append(events, produced...)
			}

			if !sendStreamBatch(ctx, out, streamBatch{events: events}) {
				return attemptResult{kind: attemptFinished}
			}
			if containsTerminalEvent(events) {
				return attemptResult{kind: attemptFinished}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return attemptResult{
					kind:   attemptFatal,
					detail: "the LLM stream ended before the response completed",
				}
			}
			return attemptResult{kind: attemptFatal, detail: transportErrorDetail(readErr)}
		}
	}
}

func containsTerminalEvent(events []stream.StreamEvent) bool {
	for _, event := range events {
		switch event.(type) {
		case stream.StreamFinished, stream.StreamFailedEvent:
			return true
		}
	}
	return false
}

// transportErrorDetail keeps the operator-facing cause of a connect, dial-guard,
// or per-chunk failure. A total-timeout cutoff reads as a timeout rather than a
// bare context error.
func transportErrorDetail(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the LLM call attempt exceeded its total timeout"
	}
	return err.Error()
}

// shortStatus is the attempt hook's class/detail for a non-2xx response: the
// status line only, never a body snippet.
func shortStatus(status int) string {
	phrase := http.StatusText(status)
	if phrase == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	return fmt.Sprintf("HTTP %d %s", status, phrase)
}

// nonSuccessDetail renders the bounded operator-only body snippet for a non-2xx
// response. A redirect's Location is carried in the snippet and never fetched:
// the client does not follow redirects, so this detail is the only place the
// target appears.
func nonSuccessDetail(response *http.Response) string {
	phrase := http.StatusText(response.StatusCode)
	if phrase == "" {
		phrase = "status"
	}

	snippet := readBounded(response.Body, errorSnippetLimit)
	var builder strings.Builder
	fmt.Fprintf(&builder, "HTTP %d %s:", response.StatusCode, phrase)
	if location := response.Header.Get("Location"); location != "" {
		builder.WriteString("\nLocation: ")
		builder.WriteString(location)
	}
	if snippet != "" {
		builder.WriteString("\n")
		builder.WriteString(snippet)
	}
	return builder.String()
}

// readBounded reads at most limit bytes and marks a longer body as truncated.
func readBounded(reader io.Reader, limit int) string {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil && len(data) == 0 {
		return ""
	}
	if len(data) > limit {
		return string(data[:limit]) + "...[truncated]"
	}
	return string(data)
}
