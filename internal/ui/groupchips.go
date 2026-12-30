package ui

import (
	"fmt"

	"github.com/usestring/gate-inbox/internal/status"
)

// A group header on the desk draws one "glyph n" chip per state in its
// subtree. On a phone that row is 48 columns, and the chips there were the
// ones a cut took first and a reader could least tell apart: errored and
// dead share ✕, so a header read "✕ 3 … ✕ 2" with nothing to say which was
// which, and the six chips of a busy group pushed the last one, often the
// one that needed a person, off the row. So the compact rail spells only
// what needs the operator, first, and folds the rest into one quiet count.
// The quiet states are already said by colour on the session rows; on the
// header they were only width.

// phoneGroupChips is a group header's rollup on the compact rail: waiting
// and failed counts in their tints, then "+n" for every other session in the
// subtree, or "n agents" when nothing there needs anyone. "" for a subtree
// with no sessions, which the row then says in words.
func (m *Model) phoneGroupChips(group string) string {
	counts := m.groupStatusCounts(group)
	waiting := counts[status.Waiting]
	// Errored and dead are one glyph on every session row, so they are one
	// chip here: two ✕ chips read as one state counted twice.
	failed := counts[status.Errored] + counts[status.Dead]
	total := 0
	for _, n := range counts {
		total += n
	}
	if total == 0 {
		return ""
	}
	var out string
	if waiting > 0 {
		out = statusTint(status.Waiting, fmt.Sprintf("%s %d", statusGlyph(status.Waiting), waiting))
	}
	if failed > 0 {
		if out != "" {
			out += subtleText("  ")
		}
		out += statusTint(status.Errored, fmt.Sprintf("%s %d", statusGlyph(status.Errored), failed))
	}
	rest := total - waiting - failed
	switch {
	case out == "" && rest == 1:
		return subtleText("1 agent")
	case out == "":
		return subtleText(fmt.Sprintf("%d agents", rest))
	case rest > 0:
		out += subtleText(fmt.Sprintf("  +%d", rest))
	}
	return out
}
