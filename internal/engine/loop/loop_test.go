package loop

import (
	"reflect"
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
)

func serverTools(name string) bool {
	return name == "web_search" || name == "web_scrape"
}

func conversation() []LoopMessage {
	return []LoopMessage{Inherited{Role: User}, Inherited{Role: User}}
}

func someUsage(input, output int) usage.Usage {
	return usage.Usage{
		InputTokens:  input,
		OutputTokens: output,
		TotalTokens:  input + output,
	}
}

func textResponse(text string) turn.LlmResponse {
	return turn.LlmResponse{Text: text, ToolCalls: []turn.ToolCall{}}
}

func completed(response turn.LlmResponse, used usage.Usage) FromStream {
	return FromStream{
		Event: stream.StreamFinished{
			Response:    response,
			Usage:       used,
			NoUsageData: false,
		},
		ElapsedMS: 42,
	}
}

func suggestCall() turn.ToolCall {
	return turn.ToolCall{
		ID:   "tc_1",
		Name: "suggest_command",
		Input: map[string]any{
			"command":    "ls",
			"confidence": "high",
			"danger":     "low",
		},
	}
}

func searchCall() turn.ToolCall {
	return turn.ToolCall{
		ID:    "tc_s",
		Name:  "web_search",
		Input: map[string]any{"query": "gleam"},
	}
}

func clientCall() turn.ToolCall {
	return turn.ToolCall{ID: "tc_c", Name: "read_file", Input: map[string]any{}}
}

func strPtr(value string) *string { return &value }

func assertEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

func assertActive(t *testing.T, state State) {
	t.Helper()
	if _, ok := state.Status.(Active); !ok {
		t.Fatalf("status = %#v, want Active", state.Status)
	}
}

func assertFinished(t *testing.T, state State) Finished {
	t.Helper()
	finished, ok := state.Status.(Finished)
	if !ok {
		t.Fatalf("status = %#v, want Finished", state.Status)
	}
	return finished
}

func wantAwaitEvent(t *testing.T, dispatch Dispatch) AwaitEvent {
	t.Helper()
	event, ok := dispatch.(AwaitEvent)
	if !ok {
		t.Fatalf("dispatch = %#v, want AwaitEvent", dispatch)
	}
	return event
}

func wantAwaitInput(t *testing.T, dispatch Dispatch) AwaitInput {
	t.Helper()
	input, ok := dispatch.(AwaitInput)
	if !ok {
		t.Fatalf("dispatch = %#v, want AwaitInput", dispatch)
	}
	return input
}

func wantTerminal(t *testing.T, dispatch Dispatch) Terminal {
	t.Helper()
	terminal, ok := dispatch.(Terminal)
	if !ok {
		t.Fatalf("dispatch = %#v, want Terminal", dispatch)
	}
	return terminal
}

// Mirrors start_requests_first_llm_call_test.
func TestStartRequestsFirstLlmCall(t *testing.T) {
	state, dispatch := Start("sess", conversation(), serverTools)

	assertActive(t, state)
	if state.Iteration != 0 {
		t.Fatalf("iteration = %d, want 0", state.Iteration)
	}

	want := AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: LlmRequested{
				Iteration:    0,
				EventOrder:   1,
				Conversation: conversation(),
			}},
			SendStatus{Status: Thinking},
		},
		Trigger: CallLlm{Conversation: conversation(), Iteration: 0},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors stream_deltas_are_forwarded_without_lifecycle_decisions_test.
func TestStreamDeltasAreForwardedWithoutLifecycleDecisions(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	state, dispatch := Step(state, FromStream{
		Event:     stream.TextDelta("hello "),
		ElapsedMS: 1,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{SendTextDelta{Text: "hello "}}})

	state, dispatch = Step(state, FromStream{
		Event:     stream.ReasoningDelta("thinking"),
		ElapsedMS: 2,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{SendReasoningDelta{Text: "thinking"}}})

	state, dispatch = Step(state, FromStream{
		Event:     stream.UsageReported{Usage: someUsage(1, 0)},
		ElapsedMS: 3,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})
}

// Mirrors streaming_tool_progress_is_forwarded_but_not_classified_test.
func TestStreamingToolProgressIsForwardedButNotClassified(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	call := searchCall()

	state, dispatch := Step(state, FromStream{
		Event:     stream.ToolCallStarted{ID: call.ID, Name: call.Name},
		ElapsedMS: 1,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{
		SendToolCallStarted{ID: "tc_s", Name: "web_search"},
	}})

	state, dispatch = Step(state, FromStream{
		Event:     stream.ToolCallInputDelta{ID: call.ID, Delta: `{"query":`},
		ElapsedMS: 2,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})

	state, dispatch = Step(state, FromStream{
		Event:     stream.ToolCallFinished{Call: call},
		ElapsedMS: 3,
	})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})
}

// Mirrors stream_finished_uses_existing_completion_decisions_test.
func TestStreamFinishedUsesExistingCompletionDecisions(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	state, dispatch := Step(state, completed(textResponse("hello"), someUsage(10, 5)))
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "hello",
				ToolCalls:  []turn.ToolCall{},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendDone{Usage: someUsage(10, 5)},
		},
		Outcome: Success{
			Usage:   someUsage(10, 5),
			Summary: turn.SessionSummary{TurnCount: 2},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors stream_finished_without_usage_warns_and_records_zero_usage_test.
func TestStreamFinishedWithoutUsageWarnsAndRecordsZeroUsage(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	state, dispatch := Step(state, FromStream{
		Event: stream.StreamFinished{
			Response:    textResponse("hello"),
			Usage:       usage.Zero(),
			NoUsageData: true,
		},
		ElapsedMS: 42,
	})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			WarnNoUsageData{},
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "hello",
				ToolCalls:  []turn.ToolCall{},
				Usage:      usage.Zero(),
				DurationMS: 42,
			}},
			SendDone{Usage: usage.Zero()},
		},
		Outcome: Success{
			Usage:   usage.Zero(),
			Summary: turn.SessionSummary{TurnCount: 2},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors text_only_completes_the_turn_test.
func TestTextOnlyCompletesTheTurn(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	state, dispatch := Step(state, completed(textResponse("hello"), someUsage(10, 5)))
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "hello",
				ToolCalls:  []turn.ToolCall{},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendDone{Usage: someUsage(10, 5)},
		},
		Outcome: Success{
			Usage:   someUsage(10, 5),
			Summary: turn.SessionSummary{TurnCount: 2},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors final_suggest_sends_tool_calls_and_summary_test.
func TestFinalSuggestSendsToolCallsAndSummary(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{Text: "", ToolCalls: []turn.ToolCall{suggestCall()}}

	state, dispatch := Step(state, completed(response, someUsage(10, 5)))
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "",
				ToolCalls:  []turn.ToolCall{suggestCall()},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendToolCalls{Calls: []turn.ToolCall{suggestCall()}},
			SendDone{Usage: someUsage(10, 5)},
		},
		Outcome: Success{
			Usage: someUsage(10, 5),
			Summary: turn.SessionSummary{
				Confidence: strPtr("high"),
				Danger:     strPtr("low"),
				TurnCount:  2,
			},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors empty_response_retries_test.
func TestEmptyResponseRetries(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	state, dispatch := Step(state, completed(textResponse("   "), someUsage(3, 0)))
	assertActive(t, state)
	if state.Iteration != 1 {
		t.Fatalf("iteration = %d, want 1", state.Iteration)
	}

	event := wantAwaitEvent(t, dispatch)
	want := AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "   ",
				ToolCalls:  []turn.ToolCall{},
				Usage:      someUsage(3, 0),
				DurationMS: 42,
			}},
			EmitTrace{Event: LlmRequested{
				Iteration:    1,
				EventOrder:   4,
				Conversation: conversation(),
			}},
			SendStatus{Status: Thinking},
		},
		Trigger: CallLlm{Conversation: conversation(), Iteration: 1},
	}
	assertEqual(t, event, want)
}

// Mirrors empty_responses_hit_iteration_cap_test.
func TestEmptyResponsesHitIterationCap(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	// 49 empty responses advance to iteration 49; the 50th hits the cap.
	for i := 0; i < 49; i++ {
		state, _ = Step(state, completed(textResponse(""), someUsage(1, 0)))
	}
	if state.Iteration != 49 {
		t.Fatalf("iteration after 49 empty responses = %d, want 49", state.Iteration)
	}

	state, dispatch := Step(state, completed(textResponse(""), someUsage(1, 0)))
	assertFinished(t, state)

	terminal := wantTerminal(t, dispatch)
	if len(terminal.Sends) != 2 {
		t.Fatalf("sends = %#v, want trace + error", terminal.Sends)
	}
	if _, ok := terminal.Sends[0].(EmitTrace); !ok {
		t.Fatalf("send[0] = %#v, want EmitTrace", terminal.Sends[0])
	}
	assertEqual(t, terminal.Sends[1], SendError{
		Message: "Max tool execution limit reached",
		Code:    "generation_failed",
	})

	// A billed outcome, not Failed: capped turns charge for the generations
	// they ran.
	exhausted, ok := terminal.Outcome.(IterationsExhausted)
	if !ok {
		t.Fatalf("outcome = %#v, want IterationsExhausted", terminal.Outcome)
	}
	// All fifty calls' usage accumulated.
	if exhausted.Usage.InputTokens != 50 {
		t.Fatalf("input tokens = %d, want 50", exhausted.Usage.InputTokens)
	}
}

// Mirrors budget_exhausted_stops_the_turn_and_bills_accrued_usage_test.
func TestBudgetExhaustedStopsTheTurnAndBillsAccruedUsage(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{Text: "", ToolCalls: []turn.ToolCall{searchCall()}}
	state, _ = Step(state, completed(response, someUsage(10, 5)))

	result := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "ok"}
	state, _ = Step(state, ToolCompleted{Result: result, DurationMS: 1})
	if state.Iteration != 1 {
		t.Fatalf("iteration = %d, want 1", state.Iteration)
	}

	state, dispatch := Step(state, BudgetExhausted{
		Detail: "input credit limit reached mid-turn",
	})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{SendError{
			Message: "Usage limit exceeded",
			Code:    "usage_limit_exceeded",
		}},
		Outcome: CreditExhausted{
			Usage:  someUsage(10, 5),
			Detail: "input credit limit reached mid-turn",
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors server_tools_execute_and_continue_test.
func TestServerToolsExecuteAndContinue(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{
		Text:      "searching...",
		ToolCalls: []turn.ToolCall{searchCall()},
	}

	state, dispatch := Step(state, completed(response, someUsage(10, 5)))
	wantStart := AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "searching...",
				ToolCalls:  []turn.ToolCall{searchCall()},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendToolCalls{Calls: []turn.ToolCall{searchCall()}},
			SendStatus{Status: Searching},
		},
		Trigger: ExecuteServerTools{Calls: []turn.ToolCall{searchCall()}},
	}
	assertEqual(t, dispatch, wantStart)

	result := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "found"}
	state, dispatch = Step(state, ToolCompleted{Result: result, DurationMS: 7})
	assertActive(t, state)
	if state.Iteration != 1 {
		t.Fatalf("iteration = %d, want 1", state.Iteration)
	}

	conv := append(conversation(),
		AssistantToolUse{Text: "searching...", ToolCalls: []turn.ToolCall{searchCall()}},
		ToolResultMessage{ToolCallID: "tc_s", Content: "found"},
	)
	wantContinue := AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: ToolExecuted{
				Iteration:  0,
				EventOrder: 3,
				Result:     result,
				Input:      searchCall().Input,
				DurationMS: 7,
			}},
			SendToolResults{Results: []turn.ToolResult{result}},
			EmitTrace{Event: LlmRequested{
				Iteration:    1,
				EventOrder:   4,
				Conversation: conv,
			}},
			SendStatus{Status: Thinking},
		},
		Trigger: CallLlm{Conversation: conv, Iteration: 1},
	}
	assertEqual(t, dispatch, wantContinue)

	// The conversation grew by the assistant tool-use message and the result.
	assertEqual(t, state.Conversation, conv)

	// A subsequent text answer completes with aggregated usage.
	_, dispatch = Step(state, completed(textResponse("answer"), someUsage(20, 10)))
	terminal := wantTerminal(t, dispatch)
	done, ok := terminal.Sends[1].(SendDone)
	if !ok {
		t.Fatalf("send[1] = %#v, want SendDone", terminal.Sends[1])
	}
	if done.Usage.InputTokens != 30 || done.Usage.OutputTokens != 15 {
		t.Fatalf("done usage = %#v, want 30/15", done.Usage)
	}
	if _, ok := terminal.Outcome.(Success); !ok {
		t.Fatalf("outcome = %#v, want Success", terminal.Outcome)
	}
}

// Mirrors client_tools_pause_directly_test.
func TestClientToolsPauseDirectly(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{Text: "", ToolCalls: []turn.ToolCall{clientCall()}}

	state, dispatch := Step(state, completed(response, someUsage(10, 5)))
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "",
				ToolCalls:  []turn.ToolCall{clientCall()},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendToolCalls{Calls: []turn.ToolCall{clientCall()}},
			SendStatus{Status: WaitingForTools},
			SendDone{Usage: someUsage(10, 5)},
		},
		Outcome: PausedForClientTools{Usage: someUsage(10, 5)},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors mixed_tools_run_server_then_hand_off_test.
func TestMixedToolsRunServerThenHandOff(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{
		Text:      "",
		ToolCalls: []turn.ToolCall{searchCall(), clientCall()},
	}

	state, dispatch := Step(state, completed(response, someUsage(10, 5)))
	wantStart := AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: LlmResponded{
				Iteration:  0,
				EventOrder: 2,
				Text:       "",
				ToolCalls:  []turn.ToolCall{searchCall(), clientCall()},
				Usage:      someUsage(10, 5),
				DurationMS: 42,
			}},
			SendToolCalls{Calls: []turn.ToolCall{searchCall()}},
			SendStatus{Status: Searching},
		},
		Trigger: ExecuteServerTools{Calls: []turn.ToolCall{searchCall()}},
	}
	assertEqual(t, dispatch, wantStart)

	result := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "found"}
	state, dispatch = Step(state, ToolCompleted{Result: result, DurationMS: 3})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{
			EmitTrace{Event: ToolExecuted{
				Iteration:  0,
				EventOrder: 3,
				Result:     result,
				Input:      searchCall().Input,
				DurationMS: 3,
			}},
			SendToolResults{Results: []turn.ToolResult{result}},
			SendToolCalls{Calls: []turn.ToolCall{clientCall()}},
			SendStatus{Status: WaitingForTools},
			SendDone{Usage: someUsage(10, 5)},
		},
		Outcome: PausedForClientTools{Usage: someUsage(10, 5)},
	}
	assertEqual(t, dispatch, want)

	// The executed server tool exchange is recorded in the conversation even
	// though the turn pauses for the client tool.
	conv := append(conversation(),
		AssistantToolUse{Text: "", ToolCalls: []turn.ToolCall{searchCall()}},
		ToolResultMessage{ToolCallID: "tc_s", Content: "found"},
	)
	assertEqual(t, state.Conversation, conv)
}

// Mirrors llm_failures_map_to_errors_test.
func TestLlmFailuresMapToErrors(t *testing.T) {
	cases := []struct {
		err       stream.ProviderError
		message   string
		code      string
		errorType string
	}{
		{stream.RateLimited{}, "LLM rate limit exceeded, please retry", "llm_rate_limit", "llm_rate_limit"},
		{stream.Unavailable{}, "LLM service temporarily unavailable", "llm_unavailable", "llm_unavailable"},
		{stream.GenerationFailed{}, "Failed to generate response", "generation_failed", "generation_failed"},
		{stream.StreamProcessingFailed{}, "Failed to process LLM response", "generation_failed", "generation_failed"},
		{stream.InvalidToolInput{ToolID: "tc_1", InputJSON: "{"}, "Failed to process LLM response", "generation_failed", "generation_failed"},
		{stream.StreamCrashed{}, "Streaming error occurred", "internal_error", "internal_error"},
	}

	for _, testCase := range cases {
		expectedDetail, hasDetail := stream.Detail(testCase.err)
		var detail *string
		if hasDetail {
			detail = &expectedDetail
		}

		state, _ := Start("sess", conversation(), serverTools)
		state, dispatch := Step(state, FromStream{
			Event: stream.StreamFailedEvent{
				Error:        testCase.err,
				PartialUsage: nil,
			},
			ElapsedMS: 5,
		})
		assertFinished(t, state)

		want := Terminal{
			Sends: []Command{SendError{
				Message: testCase.message,
				Code:    testCase.code,
			}},
			Outcome: Failed{
				ErrorType:   testCase.errorType,
				ErrorDetail: detail,
				Usage:       usage.Zero(),
			},
		}
		assertEqual(t, dispatch, want)
	}
}

// Mirrors transport_failures_classify_by_http_status_test.
func TestTransportFailuresClassifyByHTTPStatus(t *testing.T) {
	// The transport shim formats pre-stream non-2xx responses as
	// "HTTP <status> <phrase>: <body>"; 429/5xx classify like their mid-stream
	// equivalents, everything else stays a generic upstream error. The detail
	// (which may include a provider body snippet) is recorded, never sent to
	// the client.
	cases := []struct {
		detail          string
		expectedType    string
		expectedMessage string
	}{
		{"HTTP 429 Too Many Requests: slow down", "llm_rate_limit", "LLM rate limit exceeded, please retry"},
		{"HTTP 500 Internal Server Error: boom", "llm_unavailable", "LLM service temporarily unavailable"},
		{"HTTP 502 Bad Gateway: nope", "llm_unavailable", "LLM service temporarily unavailable"},
		{"HTTP 400 Bad Request: bad input", "upstream_error", "LLM request failed, please retry"},
		{"connection refused", "upstream_error", "LLM request failed, please retry"},
	}

	for _, testCase := range cases {
		state, _ := Start("sess", conversation(), serverTools)
		_, dispatch := Step(state, FromStream{
			Event: stream.StreamFailedEvent{
				Error:        stream.TransportFailed{Detail: testCase.detail},
				PartialUsage: nil,
			},
			ElapsedMS: 5,
		})

		terminal := wantTerminal(t, dispatch)
		assertEqual(t, terminal.Sends, []Command{SendError{
			Message: testCase.expectedMessage,
			Code:    testCase.expectedType,
		}})

		failed, ok := terminal.Outcome.(Failed)
		if !ok {
			t.Fatalf("outcome = %#v, want Failed", terminal.Outcome)
		}
		if failed.ErrorType != testCase.expectedType {
			t.Fatalf("error type = %q, want %q", failed.ErrorType, testCase.expectedType)
		}
		if failed.ErrorDetail == nil || *failed.ErrorDetail != testCase.detail {
			t.Fatalf("detail = %v, want %q", failed.ErrorDetail, testCase.detail)
		}
	}
}

// Mirrors provider_error_detail_reaches_failed_outcome_test.
func TestProviderErrorDetailReachesFailedOutcome(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	_, dispatch := Step(state, FromStream{
		Event: stream.StreamFailedEvent{
			Error:        stream.RateLimited{Detail: strPtr("openai: slow down")},
			PartialUsage: nil,
		},
		ElapsedMS: 5,
	})

	// The client message stays generic; the provider's detail is recorded.
	terminal := wantTerminal(t, dispatch)
	_, ok := terminal.Sends[0].(SendError)
	if !ok {
		t.Fatalf("send = %#v, want SendError", terminal.Sends[0])
	}
	sendError := terminal.Sends[0].(SendError)
	if sendError.Message != "LLM rate limit exceeded, please retry" {
		t.Fatalf("message = %q, want the generic rate-limit message", sendError.Message)
	}

	failed, ok := terminal.Outcome.(Failed)
	if !ok {
		t.Fatalf("outcome = %#v, want Failed", terminal.Outcome)
	}
	if failed.ErrorDetail == nil || *failed.ErrorDetail != "openai: slow down" {
		t.Fatalf("detail = %v, want openai: slow down", failed.ErrorDetail)
	}
}

// Mirrors llm_failure_rolls_up_partial_usage_test.
func TestLlmFailureRollsUpPartialUsage(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	// First a successful tool loop iteration accrues usage.
	response := turn.LlmResponse{Text: "", ToolCalls: []turn.ToolCall{searchCall()}}
	state, _ = Step(state, completed(response, someUsage(10, 5)))
	result := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "ok"}
	state, _ = Step(state, ToolCompleted{Result: result, DurationMS: 1})

	// Then the next call dies with partial usage reported.
	partial := someUsage(4, 0)
	_, dispatch := Step(state, FromStream{
		Event: stream.StreamFailedEvent{
			Error:        stream.GenerationFailed{},
			PartialUsage: &partial,
		},
		ElapsedMS: 5,
	})

	terminal := wantTerminal(t, dispatch)
	failed, ok := terminal.Outcome.(Failed)
	if !ok {
		t.Fatalf("outcome = %#v, want Failed", terminal.Outcome)
	}
	if failed.Usage.InputTokens != 14 || failed.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %#v, want 14 input / 5 output", failed.Usage)
	}
}

// Mirrors no_usage_data_warns_test.
func TestNoUsageDataWarns(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	event := FromStream{
		Event: stream.StreamFinished{
			Response:    textResponse("hi"),
			Usage:       usage.Zero(),
			NoUsageData: true,
		},
		ElapsedMS: 1,
	}

	_, dispatch := Step(state, event)
	terminal := wantTerminal(t, dispatch)
	if len(terminal.Sends) < 2 {
		t.Fatalf("sends = %#v, want WarnNoUsageData then EmitTrace", terminal.Sends)
	}
	if _, ok := terminal.Sends[0].(WarnNoUsageData); !ok {
		t.Fatalf("send[0] = %#v, want WarnNoUsageData", terminal.Sends[0])
	}
	if _, ok := terminal.Sends[1].(EmitTrace); !ok {
		t.Fatalf("send[1] = %#v, want EmitTrace", terminal.Sends[1])
	}
}

// Mirrors responses_accumulate_for_analytics_test.
func TestResponsesAccumulateForAnalytics(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	response := turn.LlmResponse{Text: "looking", ToolCalls: []turn.ToolCall{searchCall()}}
	state, _ = Step(state, completed(response, someUsage(1, 1)))
	result := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "ok"}
	state, _ = Step(state, ToolCompleted{Result: result, DurationMS: 1})
	state, _ = Step(state, completed(textResponse("answer"), someUsage(1, 1)))

	assertEqual(t, state.Responses.Text, []string{"looking", "answer"})
	if len(state.Responses.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v, want one", state.Responses.ToolCalls)
	}
	if state.Responses.ToolCalls[0].Summary != `[TOOL] Searched for "gleam"` {
		t.Fatalf("summary = %q, want the web_search summary", state.Responses.ToolCalls[0].Summary)
	}
}

// Mirrors disconnect_mid_stream_drains_muted_then_cancels_test.
func TestDisconnectMidStreamDrainsMutedThenCancels(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)

	// The stream is producing events when the client drops.
	state, _ = Step(state, FromStream{Event: stream.TextDelta("hel"), ElapsedMS: 1})
	state, dispatch := Step(state, ClientDisconnected{})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})

	// Further deltas are consumed but no longer produce client sends.
	state, dispatch = Step(state, FromStream{Event: stream.TextDelta("lo"), ElapsedMS: 2})
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})

	// When the stream resolves, the turn cancels - billing the drained call's
	// usage and still emitting its trace (a host effect, not a send).
	state, dispatch = Step(state, completed(textResponse("hello"), someUsage(10, 5)))
	assertFinished(t, state)

	terminal := wantTerminal(t, dispatch)
	if len(terminal.Sends) != 1 {
		t.Fatalf("sends = %#v, want only the LlmResponded trace", terminal.Sends)
	}
	if _, ok := terminal.Sends[0].(EmitTrace); !ok {
		t.Fatalf("send[0] = %#v, want EmitTrace", terminal.Sends[0])
	}
	cancelled, ok := terminal.Outcome.(Cancelled)
	if !ok {
		t.Fatalf("outcome = %#v, want Cancelled", terminal.Outcome)
	}
	if cancelled.Usage != someUsage(10, 5) {
		t.Fatalf("usage = %#v, want 10/5", cancelled.Usage)
	}
}

// Mirrors disconnect_before_stream_cancels_without_calling_llm_test.
func TestDisconnectBeforeStreamCancelsWithoutCallingLlm(t *testing.T) {
	// A send failed before this iteration's stream produced anything (e.g. the
	// thinking status): cancel immediately, no LLM call.
	state, _ := Start("sess", conversation(), serverTools)
	state, dispatch := Step(state, ClientDisconnected{})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{},
		Outcome: Cancelled{
			Usage:   usage.Zero(),
			Summary: turn.SessionSummary{TurnCount: 2},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors disconnect_at_tools_boundary_cancels_before_executing_test.
func TestDisconnectAtToolsBoundaryCancelsBeforeExecuting(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{Text: "", ToolCalls: []turn.ToolCall{searchCall()}}
	state, _ = Step(state, completed(response, someUsage(10, 5)))

	// Awaiting server tools: the disconnect cancels rather than running tools,
	// billing the generation that already completed.
	state, dispatch := Step(state, ClientDisconnected{})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{},
		Outcome: Cancelled{
			Usage:   someUsage(10, 5),
			Summary: turn.SessionSummary{TurnCount: 2},
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors disconnect_mutes_stream_failure_error_send_test.
func TestDisconnectMutesStreamFailureErrorSend(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	state, _ = Step(state, FromStream{Event: stream.TextDelta("x"), ElapsedMS: 1})
	state, _ = Step(state, ClientDisconnected{})

	// A stream failure after disconnect still records the failure outcome, but
	// the error send is muted - the socket is gone.
	partial := someUsage(3, 0)
	state, dispatch := Step(state, FromStream{
		Event: stream.StreamFailedEvent{
			Error:        stream.Unavailable{},
			PartialUsage: &partial,
		},
		ElapsedMS: 9,
	})
	assertFinished(t, state)

	want := Terminal{
		Sends: []Command{},
		Outcome: Failed{
			ErrorType:   "llm_unavailable",
			ErrorDetail: nil,
			Usage:       someUsage(3, 0),
		},
	}
	assertEqual(t, dispatch, want)
}

// Mirrors tools_resolve_one_at_a_time_and_complete_by_predicate_test.
func TestToolsResolveOneAtATimeAndCompleteByPredicate(t *testing.T) {
	secondCall := turn.ToolCall{ID: "tc_2", Name: "web_scrape", Input: map[string]any{}}

	state, _ := Start("sess", conversation(), serverTools)
	response := turn.LlmResponse{
		Text:      "looking",
		ToolCalls: []turn.ToolCall{searchCall(), secondCall},
	}
	state, _ = Step(state, completed(response, someUsage(10, 5)))

	// First completion: traced and sent, but the iteration keeps waiting on the
	// other tool.
	first := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "found"}
	state, dispatch := Step(state, ToolCompleted{Result: first, DurationMS: 7})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{
		EmitTrace{Event: ToolExecuted{
			Iteration:  0,
			EventOrder: 3,
			Result:     first,
			Input:      searchCall().Input,
			DurationMS: 7,
		}},
		SendToolResults{Results: []turn.ToolResult{first}},
	}})

	// Second completion satisfies the predicate: the exchange is recorded (in
	// call order) and the loop continues with another LLM call.
	second := turn.ToolResult{ID: "tc_2", Name: "web_scrape", Result: "page"}
	state, dispatch = Step(state, ToolCompleted{Result: second, DurationMS: 3})
	if state.Iteration != 1 {
		t.Fatalf("iteration = %d, want 1", state.Iteration)
	}

	event := wantAwaitEvent(t, dispatch)
	conv := append(conversation(),
		AssistantToolUse{Text: "looking", ToolCalls: []turn.ToolCall{searchCall(), secondCall}},
		ToolResultMessage{ToolCallID: "tc_s", Content: "found"},
		ToolResultMessage{ToolCallID: "tc_2", Content: "page"},
	)
	assertEqual(t, event.Trigger, CallLlm{Conversation: conv, Iteration: 1})
	if len(event.Sends) != 4 {
		t.Fatalf("sends = %#v, want tool trace, result, llm trace, status", event.Sends)
	}
	if _, ok := event.Sends[0].(EmitTrace); !ok {
		t.Fatalf("send[0] = %#v, want EmitTrace", event.Sends[0])
	}
	if _, ok := event.Sends[1].(SendToolResults); !ok {
		t.Fatalf("send[1] = %#v, want SendToolResults", event.Sends[1])
	}
	assertEqual(t, state.Conversation, conv)
}

// Mirrors duplicate_tool_completion_is_ignored_test.
func TestDuplicateToolCompletionIsIgnored(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	secondCall := turn.ToolCall{ID: "tc_2", Name: "web_scrape", Input: map[string]any{}}
	response := turn.LlmResponse{
		Text:      "",
		ToolCalls: []turn.ToolCall{searchCall(), secondCall},
	}
	state, _ = Step(state, completed(response, someUsage(1, 1)))

	first := turn.ToolResult{ID: "tc_s", Name: "web_search", Result: "found"}
	state, _ = Step(state, ToolCompleted{Result: first, DurationMS: 1})

	// A duplicate delivery neither double-records nor completes the turn.
	state, dispatch := Step(state, ToolCompleted{Result: first, DurationMS: 1})
	assertActive(t, state)
	assertEqual(t, dispatch, AwaitInput{Sends: []Command{}})
}

// Mirrors the "late events after termination restate the outcome" rule from
// the FSM source (no dedicated Gleam test function).
func TestLateEventsAfterTerminationRestateOutcome(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	state, first := Step(state, completed(textResponse("hello"), someUsage(10, 5)))
	assertFinished(t, state)
	firstTerminal := wantTerminal(t, first)

	state, dispatch := Step(state, FromStream{Event: stream.TextDelta("late"), ElapsedMS: 1})
	assertFinished(t, state)

	// No sends are replayed; only the outcome is restated.
	assertEqual(t, dispatch, Terminal{
		Sends:   []Command{},
		Outcome: firstTerminal.Outcome,
	})
}

// A driver records every dispatch command, including muted ones, by observing
// Transition before the mute (blueprint 3.11).
func TestTransitionExposesMutedSends(t *testing.T) {
	state, _ := Start("sess", conversation(), serverTools)
	state, _ = Step(state, FromStream{Event: stream.TextDelta("x"), ElapsedMS: 1})
	state, _ = Step(state, ClientDisconnected{})

	state, dispatch := Transition(state, FromStream{
		Event:     stream.StreamFailedEvent{Error: stream.Unavailable{}},
		ElapsedMS: 9,
	})
	assertFinished(t, state)

	// The unmuted transition still carries the wire-facing error send.
	terminal := wantTerminal(t, dispatch)
	if len(terminal.Sends) != 1 {
		t.Fatalf("transition sends = %#v, want the error send", terminal.Sends)
	}
	if _, ok := terminal.Sends[0].(SendError); !ok {
		t.Fatalf("send[0] = %#v, want SendError", terminal.Sends[0])
	}

	// The mute removes it for delivery.
	assertEqual(t, MuteSendsWhenDisconnected(state, dispatch), Terminal{
		Sends:   []Command{},
		Outcome: terminal.Outcome,
	})
}
