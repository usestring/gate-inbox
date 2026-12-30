package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// On a phone a tap is the only precise input, and ↵ is a key the operator
// has to find on a soft keyboard. So a session row there takes the same two
// taps as an ask card's choice: the first selects the row and arms it, and a
// second on the same row within the window opens it the way ↵ would. The
// armed row says so in place of its meta, so the second tap is never a
// guess. A desk keeps one click as a select: it has ↵ under the hand, and a
// click there is often only meant to read the preview.

// rowArm is a session row tapped once on a phone, waiting for the tap that
// opens it.
type rowArm struct {
	sessionID string
	until     time.Time
}

// rowTapCue is what an armed row reads in place of its meta.
const rowTapCue = "tap again to open"

// rowTapOpens reports whether a tap on a session row arms it rather than
// only selecting it: the list on a phone.
func (m *Model) rowTapOpens() bool {
	return m.mode == modeList && m.phoneKeys()
}

// rowArmed reports whether the session's row is waiting for its second tap.
func (m *Model) rowArmed(id string) bool {
	return id != "" && m.rowArm.sessionID == id && !m.rowArm.until.IsZero() && !m.now().After(m.rowArm.until)
}

// tapSessionRow answers a tap on the session row at index i on a phone. A
// second tap on the armed, selected row opens it; any other tap selects the
// row and arms it.
func (m *Model) tapSessionRow(i int, id string) tea.Cmd {
	if m.cursor == i && m.rowArmed(id) {
		m.rowArm = rowArm{}
		// The same path ↵ takes, so an extension's warning before a session
		// opens still stands in the way.
		if m.holdOpen(keymap.Open) {
			return nil
		}
		var cmd tea.Cmd
		if m.enterFocuses() {
			_, cmd = m.focusSelected()
		} else {
			_, cmd = m.attachSelected()
		}
		return cmd
	}
	m.rowArm = rowArm{sessionID: id, until: m.now().Add(askArmWindow)}
	return tea.Batch(m.settleCursor(i), m.armAskExpiry())
}
