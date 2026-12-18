package diff

// A Myers line diff, used by ComputeEditPreview. The algorithm is the classic
// O(ND) greedy Myers with a trace of the furthest-reaching paths; the diff is
// capped so a pathological edit cannot exhaust memory: beyond maxEditDistance
// the preview degrades to "whole file replaced", which is still truthful.

// opKind is one edit operation.
type opKind int

const (
	opEqual opKind = iota
	opDelete
	opInsert
)

type editOp struct {
	kind opKind
	// oldIndex and newIndex are the positions consumed by this op.
	oldIndex, newIndex int
}

// maxEditDistance bounds the Myers search. Real file edits are far below it;
// past it the whole region is shown as changed.
const maxEditDistance = 2000

// lineHunks diffs the two token lists and returns the change regions.
func lineHunks(oldLines, newLines []string) []hunk {
	ops := myers(oldLines, newLines)
	var hunks []hunk
	oldPos, newPos := 0, 0
	for i := 0; i < len(ops); {
		if ops[i].kind == opEqual {
			oldPos++
			newPos++
			i++
			continue
		}
		h := hunk{beforeStart: oldPos, afterStart: newPos}
		for i < len(ops) && ops[i].kind != opEqual {
			switch ops[i].kind {
			case opDelete:
				oldPos++
			case opInsert:
				newPos++
			}
			i++
		}
		h.beforeEnd = oldPos
		h.afterEnd = newPos
		hunks = append(hunks, h)
	}
	return hunks
}

// myers returns the edit script from old to new.
func myers(oldLines, newLines []string) []editOp {
	n, m := len(oldLines), len(newLines)
	// A pure insertion or deletion needs no search.
	if n == 0 {
		ops := make([]editOp, m)
		for i := range ops {
			ops[i] = editOp{kind: opInsert, newIndex: i}
		}
		return ops
	}
	if m == 0 {
		ops := make([]editOp, n)
		for i := range ops {
			ops[i] = editOp{kind: opDelete, oldIndex: i}
		}
		return ops
	}

	max := n + m
	offset := max
	v := make([]int, 2*max+2)
	trace := make([][]int, 0, max+1)

	found := false
	for d := 0; d <= max && d <= maxEditDistance; d++ {
		snapshot := make([]int, len(v))
		copy(snapshot, v)
		trace = append(trace, snapshot)

		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && oldLines[x] == newLines[y] {
				x++
				y++
			}
			v[offset+k] = x
			if x >= n && y >= m {
				found = true
				break
			}
		}
		if found {
			break
		}
	}

	if !found {
		// Over the cap: report the whole tail as replaced.
		ops := make([]editOp, 0, n+m)
		for i := 0; i < n; i++ {
			ops = append(ops, editOp{kind: opDelete, oldIndex: i})
		}
		for i := 0; i < m; i++ {
			ops = append(ops, editOp{kind: opInsert, newIndex: i})
		}
		return ops
	}

	// Backtrack the trace into an edit script.
	var reversed []editOp
	x, y := n, m
	for d := len(trace) - 1; d >= 0; d-- {
		snapshot := trace[d]
		k := x - y
		var previousK int
		if k == -d || (k != d && snapshot[offset+k-1] < snapshot[offset+k+1]) {
			previousK = k + 1
		} else {
			previousK = k - 1
		}
		previousX := snapshot[offset+previousK]
		previousY := previousX - previousK
		for x > previousX && y > previousY {
			reversed = append(reversed, editOp{kind: opEqual, oldIndex: x - 1, newIndex: y - 1})
			x--
			y--
		}
		if d > 0 {
			if x == previousX {
				reversed = append(reversed, editOp{kind: opInsert, oldIndex: x, newIndex: y - 1})
			} else {
				reversed = append(reversed, editOp{kind: opDelete, oldIndex: x - 1, newIndex: y})
			}
			x, y = previousX, previousY
		}
	}

	ops := make([]editOp, len(reversed))
	for i := range reversed {
		ops[i] = reversed[len(reversed)-1-i]
	}
	return ops
}
