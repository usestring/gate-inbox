package ui

import (
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

// A compact row on a phone used to cut a long name at its end and, when even
// that left no room, drop the state word, so `abc-100312-sample-branch-…`
// carried neither the part of the name that told it from its neighbours nor
// whether it was waiting. Ticket-style names share a prefix and differ in
// their number and their tail, so the cut goes in the middle, and only as far
// as the state word needs.

// minCompactName is the fewest cells a name is cut to so the row can keep its
// state word. Below it the name is worth more than the word, and the row
// falls back to the glyph alone.
const minCompactName = 14

// minCompactSummary is the fewest cells a compact row's summary is drawn in.
const minCompactSummary = 20

// middleCutName is name cut to width cells with an ellipsis in its middle,
// keeping a little more of the front than the back. ok is false when the name
// already fits or the cut would leave fewer than minCompactName cells.
func middleCutName(name string, width int) (string, bool) {
	full := textfmt.Width(name)
	if width >= full || width < minCompactName {
		return name, false
	}
	keep := width - 1
	front := (keep + 1) / 2
	back := keep - front
	return ansi.Truncate(name, front, "") + "…" + ansi.TruncateLeft(name, full-back, ""), true
}
