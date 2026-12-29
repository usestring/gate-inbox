package ui

import (
	"fmt"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// layoutFrame names the frame the board draws at its current size: the phone
// frame, one panel, or two panels side by side. Only the auto layout moves
// between them on a resize; a pinned layout keeps its frame at any size, so it
// reports no frame and nothing is announced.
func (m *Model) layoutFrame() string {
	if normalizeLayout(m.layout) != layoutAuto || m.width == 0 {
		return ""
	}
	switch {
	case m.phoneKeys():
		return "phone frame"
	case m.tight():
		return "one panel"
	}
	return "two panels"
}

// announceLayoutFrame says so on the status bar when a resize moved the board
// to another frame. Turning a phone sideways, pinch-zooming or a keyboard
// coming up changes the size, and a board that silently drops its second panel
// or swaps its key hints reads as something having broken. It names the size
// that decided it and where to pin a layout so it stops moving. A message
// already on the bar wins: it is about something the operator did.
func (m *Model) announceLayoutFrame(before string) {
	after := m.layoutFrame()
	if before == "" || after == "" || after == before || m.errBar.text != "" {
		return
	}
	msg := fmt.Sprintf("%s at %d×%d", after, m.width, m.height)
	if key := m.tightCap(keymap.ContextList, keymap.Settings); key != "" {
		msg += " · pin a layout in " + key
	}
	m.reportDone(msg)
}
