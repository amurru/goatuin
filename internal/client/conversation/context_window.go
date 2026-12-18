package conversation

// Context window management for API requests.
//
// Full conversation events are always persisted to disk. This file handles
// truncation at send time so the API payload stays within a character budget.
//
// Strategy: frozen prefix + live tail. The first N turns form a stable prefix
// that stays identical across requests (maximizing prompt cache hits). The
// most recent turns form the live tail. When the total exceeds the budget,
// turns between prefix and tail are dropped with a truncation marker. The
// prefix never shifts, avoiding cache invalidation.
//
// Ports upstream client/src/context_window.rs.

// DefaultBudgetChars is the default character budget: roughly 50K tokens at
// ~4 chars/token, generous enough that truncation only kicks in for genuinely
// long sessions.
const DefaultBudgetChars = 200_000

// frozenPrefixTurns is the number of initial turns frozen as the stable
// prefix.
const frozenPrefixTurns = 1

// truncationText is the marker message inserted where turns were dropped. It
// uses the user role since the preceding prefix typically ends with an
// assistant message.
const truncationText = "[Earlier conversation context was omitted to fit within the context window. The conversation continues below.]"

// ContextWindow builds API messages from conversation events within a
// character budget.
type ContextWindow struct {
	budget int
}

// NewContextWindow builds a window with an explicit budget.
func NewContextWindow(budget int) *ContextWindow {
	return &ContextWindow{budget: budget}
}

// DefaultContextWindow builds a window with DefaultBudgetChars.
func DefaultContextWindow() *ContextWindow {
	return NewContextWindow(DefaultBudgetChars)
}

// Build projects events to API messages, dropping middle turns when the total
// exceeds the budget.
func (w *ContextWindow) Build(events []Event) []any {
	if len(events) == 0 {
		return []any{}
	}

	turns := groupIntoTurns(events)

	// Each turn converts independently: the combining logic (text + tool
	// call merging) only operates within one assistant response, which never
	// spans turn boundaries.
	turnMessages := make([][]any, len(turns))
	turnChars := make([]int, len(turns))
	totalChars := 0
	for i, turn := range turns {
		turnMessages[i] = Messages(events[turn[0]:turn[1]])
		turnChars[i] = estimateChars(turnMessages[i])
		totalChars += turnChars[i]
	}

	if totalChars <= w.budget {
		result := make([]any, 0, totalChars)
		for _, messages := range turnMessages {
			result = append(result, messages...)
		}
		return result
	}

	// Over budget: frozen prefix + live tail.
	prefixCount := frozenPrefixTurns
	if prefixCount > len(turns) {
		prefixCount = len(turns)
	}
	prefixChars := 0
	for _, chars := range turnChars[:prefixCount] {
		prefixChars += chars
	}

	marker := truncationMarker()
	markerChars := estimateChars([]any{marker})

	remaining := w.budget - prefixChars - markerChars
	if remaining < 0 {
		remaining = 0
	}

	// Work backwards from the end, accumulating tail turns that fit.
	tailStart := len(turns)
	for i := len(turns) - 1; i >= prefixCount; i-- {
		if turnChars[i] <= remaining {
			remaining -= turnChars[i]
			tailStart = i
		} else {
			break
		}
	}
	// Always include at least the most recent turn, even if it alone exceeds
	// the budget: sending something is better than nothing.
	if tailStart >= len(turns) && len(turns) > prefixCount {
		tailStart = len(turns) - 1
	}

	var result []any
	for _, messages := range turnMessages[:prefixCount] {
		result = append(result, messages...)
	}
	if tailStart > prefixCount {
		result = append(result, marker)
	}
	for _, messages := range turnMessages[tailStart:] {
		result = append(result, messages...)
	}
	return result
}

// truncationMarker is the marker message inserted where turns were dropped.
func truncationMarker() any {
	return apiMessage{Role: "user", Content: truncationText}
}

// groupIntoTurns groups events into half-open ranges. A new turn starts at
// each UserMessage or SystemContext event; everything between boundaries
// belongs to the preceding turn (assistant text, tool calls, tool results,
// out-of-band output).
func groupIntoTurns(events []Event) [][2]int {
	var turns [][2]int
	start := 0
	for i, event := range events {
		if i > start && isTurnBoundary(event) {
			turns = append(turns, [2]int{start, i})
			start = i
		}
	}
	if start < len(events) {
		turns = append(turns, [2]int{start, len(events)})
	}
	return turns
}

func isTurnBoundary(event Event) bool {
	switch event.(type) {
	case UserMessage, SystemContext:
		return true
	default:
		return false
	}
}

// estimateChars is a rough character count for messages: the JSON
// serialization length. Not exact tokens, but proportional and cheap.
func estimateChars(messages []any) int {
	total := 0
	for _, message := range messages {
		encoded, err := compactJSON(message)
		if err != nil {
			continue
		}
		total += len(encoded)
	}
	return total
}
