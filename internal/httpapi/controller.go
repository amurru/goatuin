package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/config"
	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/httpapi/sse"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/protocol/uuid"
)

// standaloneUserID is the charge/lookup identity for the unauthenticated CLI
// route. The open limiter ignores it; the tool-result store uses it to scope
// references. Hosted deployments replace the limiter and would derive a real
// identity here.
const standaloneUserID = "standalone"

// Controller ports http/controller.gleam's do_chat orchestration: decode the
// request, apply the parity feature gates, resolve the model, build the
// prompts, start the SSE stream, and hand the turn to the driver.
//
// It implements ChatHandler. All pre-stream failures are JSON via Describe;
// once the stream starts the driver owns every write.
type Controller struct {
	runner driver.Runner
	logger *observability.Logger
	now    func() time.Time
}

var _ ChatHandler = (*Controller)(nil)

// NewController builds the chat controller. runner is the P1-06 turn engine; a
// nil runner produces the internal wiring-guard 503 response instead of a
// stream. logger may be nil (no logging/redaction).
func NewController(runner driver.Runner, logger *observability.Logger) *Controller {
	return &Controller{
		runner: runner,
		logger: logger,
		now:    time.Now,
	}
}

// ServeChat implements ChatHandler for POST /api/cli/chat.
func (controller *Controller) ServeChat(writer http.ResponseWriter, request *http.Request, scope *Scope) {
	if scope == nil || scope.Instance == nil || scope.Config == nil {
		writeJSONError(writer, http.StatusInternalServerError, "internal_error", "Internal server error")
		return
	}

	// The request-scoped logger is installed by the middleware. Fall back to the
	// controller's base logger so the controller still logs when it is invoked
	// directly (tests, or a future non-HTTP caller).
	logger := scope.Logger
	if logger == nil {
		logger = controller.logger
	}

	object, ok := scope.Params.(map[string]any)
	if !ok {
		controller.preStreamError(writer, logger, NewDecodeError("expected a JSON object"))
		return
	}

	// Step 1: messages, session_id, invocation_id, context, config.
	messages := []protocol.Message{}
	if raw, present := object["messages"]; present {
		decoded, err := protocol.DecodeMessagesValue(raw)
		if err != nil {
			controller.preStreamError(writer, logger, NewDecodeError(decodeReason(err)))
			return
		}
		messages = decoded
	}
	if len(messages) == 0 {
		controller.preStreamError(writer, logger, NewMissingMessages())
		return
	}

	sessionID := ""
	if value, present := object["session_id"]; present && value != nil {
		text, isString := value.(string)
		if !isString {
			controller.preStreamError(writer, logger, NewDecodeError("session_id must be a string"))
			return
		}
		if text != "" && !uuid.Valid(text) {
			controller.preStreamError(writer, logger, NewInvalidSessionID())
			return
		}
		sessionID = text
	}
	if sessionID == "" {
		sessionID = uuid.Generate()
	}

	invocationID := ""
	if value, present := object["invocation_id"]; present && value != nil {
		text, isString := value.(string)
		if !isString {
			controller.preStreamError(writer, logger, NewDecodeError("invocation_id must be a string"))
			return
		}
		invocationID = text
	}

	decodedContext := prompt.DecodeContext(object["context"])
	catalog := scope.Instance.Catalog()
	decodedConfig := config.FromParams(scope.Params, catalog)
	rawModel := config.RawModelFromParams(scope.Params)

	// Step 2: the 180k-token conversation gate.
	if _, tooLarge := protocol.EstimateTokens(messages).(protocol.ConversationTooLarge); tooLarge {
		controller.preStreamError(writer, logger, NewConversationTooLarge())
		return
	}

	// Steps 3-4: the client version and the reference feature gates. The
	// prompt function is cleared unconditionally by the reference gate; the
	// operator's concise flag (D18) re-establishes the request's choice only
	// when the operator opted in. llm_selection_enabled is never true.
	decodedConfig.AppVersion = scope.AppVersion
	decodedPromptFn := decodedConfig.PromptFn
	gated := config.ApplyFeatureGates(decodedConfig, catalog, rawModel, true, false)
	if scope.Config.PromptFn == appconfig.PromptFnConcise {
		gated = config.RestorePromptFnAfterGate(gated, decodedPromptFn)
	}

	// Step 5: the open limiter admits everyone; a typed LimitCheckError maps
	// exactly as the reference's limit_error does.
	if _, err := scope.Instance.CheckLimit(standaloneUserID); err != nil {
		controller.preStreamError(writer, logger, mapLimitError(err))
		return
	}

	// Step 6: resolve the alias and then the backend. A catalog whose default
	// alias does not resolve is a deployment error reported like an unknown
	// model.
	resolvedAlias := config.ResolvedAlias(gated, catalog)
	providerID := config.ResolvedProviderID(gated, catalog)
	if providerID == nil {
		controller.preStreamError(writer, logger, NewUnknownModel(resolvedAlias))
		return
	}
	backend, ok := scope.Instance.Backend(*providerID, sessionID)
	if !ok {
		controller.preStreamError(writer, logger, NewUnknownModel(*providerID))
		return
	}

	// Step 6b: the internal wiring guard. This is not a taxonomy row.
	if controller.runner == nil {
		writeJSONError(writer, http.StatusServiceUnavailable, "unavailable", "Turn runner not configured")
		return
	}

	// Step 7: build both prompts once. The system prompt must stay
	// byte-identical across loop iterations and the turn context is appended
	// as the final message of every LLM call.
	settings := scope.Instance.Prompt()
	base := prompt.Select(decodedContext, gated, prompt.Host{
		DevMode:      settings.DevMode,
		SafetyPrompt: settings.SafetyPrompt,
	})
	system := prompt.AssembleSystemPrompt(
		base,
		scope.Instance.CapabilityPromptSections(gated.Capabilities),
		settings.ExtraGuidance,
	)
	turnContext := prompt.TurnContext(decodedContext, scope.CurrentDate)

	// Step 8: construct the fault-isolated recorder and emit RequestReceived
	// after model resolution, before the stream starts.
	recorder := newBufferedRecorder(scope.Instance.Recorder())
	defer recorder.Close()

	startedAt := scope.StartedAt
	if startedAt.IsZero() {
		startedAt = controller.now()
	}
	promptSum := sha256.Sum256([]byte(system))
	recorder.RequestReceived(instance.RequestEvent{
		TraceID:      scope.TraceID,
		SessionID:    sessionID,
		InvocationID: observability.SanitizeIdentifier(invocationID),
		ModelAlias:   resolvedAlias,
		ModelID:      *providerID,
		Protocol:     backend.Name(),
		// DEV-5: client-supplied identifiers enter the inspector only after
		// single-line escaping and the length cap. The raw value stays
		// available above for any upstream use.
		ClientVersion: observability.SanitizeIdentifier(clientVersionValue(scope.AppVersion)),
		PromptSHA256:  hex.EncodeToString(promptSum[:]),
		StartedAt:     startedAt,
	})

	// Step 9: resolve remote tool-result references before anything reads the
	// messages. The inline store always declines, so references degrade to the
	// placeholder rather than failing the request.
	hydrated := protocol.Hydrate(messages, func(toolUseID string) (string, bool) {
		return scope.Instance.FetchToolResult(standaloneUserID, toolUseID)
	})

	// Step 10: start the stream. A failure writing the initial status means the
	// client is already gone; abort silently (the reference sends nothing).
	sse.InitStream(writer, sessionID)
	if err := sse.SendStatus(writer, "processing"); err != nil {
		return
	}
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}

	// Step 11: hand the turn to the driver, which owns every subsequent write
	// and the recorder's Frame/LlmCall/ServerTool events. Build the per-turn
	// child from the base logger with the full request field set: adding these
	// on top of the scope logger would duplicate the keys it already carries.
	baseLogger := controller.logger
	if baseLogger == nil {
		baseLogger = logger
	}
	requestLogger := baseLogger.WithRequest(observability.RequestFields{
		TraceID:       scope.TraceID,
		SessionID:     sessionID,
		InvocationID:  invocationID,
		ModelAlias:    resolvedAlias,
		ModelID:       *providerID,
		Protocol:      backend.Name(),
		Route:         request.Method + " " + request.URL.Path,
		ClientVersion: clientVersionValue(scope.AppVersion),
	})

	// The controller's shared scrubber redacts both inspector frames (through
	// the sink) and the terminal outcome detail.
	redact := func(value string) string { return value }
	if logger != nil {
		if scrubber := logger.Scrubber(); scrubber != nil {
			redact = scrubber.Redact
		}
	}

	timeoutSeconds, retries, temperature, maxTokens := modelTiming(scope.Config, *providerID)

	observer := scope.Instance.Observer()
	if requestLogger != nil {
		observer = instance.ObserverFromLogger(requestLogger)
	}

	in := driver.Context{
		SessionID:      sessionID,
		Provider:       backend,
		System:         &system,
		Messages:       hydrated,
		TurnContext:    &turnContext,
		Tools:          scope.Instance.ToolList(gated.Capabilities),
		Temperature:    temperature,
		MaxTokens:      maxTokens,
		IsServerTool:   scope.Instance.IsServerTool,
		TimeoutSeconds: timeoutSeconds,
		Retries:        retries,
		ExecuteTool: func(ctx context.Context, call turn.ToolCall) turn.ToolResult {
			return scope.Instance.ExecuteServerTool(ctx, call)
		},
		StoreToolResult: func(result turn.ToolResult) error {
			return scope.Instance.StoreToolResult(instance.StoredToolResult{
				UserID:    standaloneUserID,
				ToolUseID: result.ID,
				ToolName:  result.Name,
				Content:   result.Result,
				IsError:   result.IsError,
			})
		},
		Recorder: recorder,
		Observer: observer,
	}
	if requestLogger != nil {
		in.AttemptLog = func(attempt driver.AttemptEvent) {
			// No bodies: Status is the short class/detail the driver computed.
			requestLogger.Info("[cli_chat] llm_attempt",
				"iteration", attempt.Iteration,
				"attempt", attempt.Attempt,
				"status", observability.SanitizeIdentifier(attempt.Status),
				"retriable", attempt.Retriable,
			)
		}
	}

	payloadLimit := scope.Config.Inspector.MaxPayloadBytes
	sink := newSSESink(writer, sessionID, recorder, redact, controller.now, payloadLimit)

	outcome := controller.runner.Run(request.Context(), in, sink)

	// Step 12: exactly one terminal Outcome. The observer's TurnCompleted is
	// P1-06's responsibility; this controller does not duplicate it. ErrorDetail
	// is operator-side detail (upstream status/body snippet), so it goes through
	// the same scrubber as inspector frames.
	recorder.Outcome(instance.OutcomeEvent{
		Outcome:     outcome.Outcome,
		ErrorCode:   outcome.ErrorCode,
		ErrorDetail: redact(outcome.ErrorDetail),
		DurationMs:  int(outcome.Duration.Milliseconds()),
		LlmCalls:    outcome.LLMCalls,
		Usage:       outcome.Usage,
	})
}

// preStreamError logs and renders one pre-stream JSON failure. It never starts
// the SSE stream. The request-scoped logger is passed in so the failure line
// carries the same trace/session/model correlation as the turn's other lines.
func (controller *Controller) preStreamError(writer http.ResponseWriter, logger *observability.Logger, err error) {
	if logger != nil {
		logger.RequestFailed(observability.PhasePreStream, err)
	}
	status, code, message := Describe(err)
	writeJSONError(writer, status, code, message)
}

// modelTiming resolves the per-model attempt timeout (seconds), retry budget,
// sampling temperature, and completion cap the driver applies to this turn
// (P1-08). The backend lookup only knows provider model IDs, so the first
// configured model with that ID wins - the same precedence ConfigBackend uses.
// An unknown entry leaves the driver defaults in place.
func modelTiming(cfg *appconfig.Config, providerID string) (int, *int, *float64, *int) {
	if cfg == nil {
		return 0, nil, nil, nil
	}
	for index := range cfg.Models {
		model := &cfg.Models[index]
		if model.Protocol != appconfig.ProtocolChatCompletions || model.ModelID != providerID {
			continue
		}
		retries := model.Retries
		return model.TimeoutSeconds, &retries, model.Temperature, model.MaxTokens
	}
	return 0, nil, nil, nil
}

// mapLimitError ports limit_error/1: a typed limiter failure is a rate-limit
// error, anything else is the internal catch-all.
func mapLimitError(err error) error {
	var limitError instance.LimitCheckError
	if errors.As(err, &limitError) {
		return NewLimitExceeded(limitError.Detail)
	}
	return NewUnknown(err.Error())
}
