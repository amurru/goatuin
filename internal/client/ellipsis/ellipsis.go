// Package ellipsis truncates a string to a budget, with a marker where
// content was dropped. It ports upstream client/src/ellipsis.rs.
//
// Grapheme-cluster semantics come from internal/protocol/text, the single
// place this codebase segments strings.
package ellipsis

import "github.com/amurru/goatuin/internal/protocol/text"

// Budget is how much room a string has.
type Budget struct {
	// Amount is the budget size.
	Amount int
	// Columns measures display columns (double-width glyphs count two);
	// otherwise it measures UTF-8 bytes.
	Columns bool
}

// Bytes budgets by UTF-8 bytes.
func Bytes(amount int) Budget { return Budget{Amount: amount} }

// Columns budgets by display columns.
func Columns(amount int) Budget { return Budget{Amount: amount, Columns: true} }

func (b Budget) cost(s string) int {
	if b.Columns {
		return text.Width(s)
	}
	return len(s)
}

// Elide is which part of an over-budget string is dropped.
type Elide int

const (
	// Middle keeps both ends: he…ld.
	Middle Elide = iota
	// End keeps the head: hello….
	End
)

// Ellipsize returns s if it fits the budget, else s with marker spliced in
// where content was dropped. Cuts only between grapheme clusters. When even
// the marker does not fit, the head is hard-truncated with no marker.
func Ellipsize(s string, budget Budget, elide Elide, marker string) string {
	if budget.cost(s) <= budget.Amount {
		return s
	}

	markerCost := budget.cost(marker)
	content := budget.Amount - markerCost
	if content < 0 {
		return s[:text.FitPrefix(s, budget.Amount, budget.cost)]
	}

	var head, tail int
	switch elide {
	case End:
		head, tail = text.FitPrefix(s, content, budget.cost), len(s)
	case Middle:
		head = text.FitPrefix(s, (content+1)/2, budget.cost)
		tail = len(s) - text.FitSuffix(s, content/2, budget.cost)
		if tail < head {
			tail = head
		}
	}
	return s[:head] + marker + s[tail:]
}
