package ui

import (
	"fmt"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// layoutFrame names the frame the board draws at its current size: the phone
// frame, one panel, or two panels side by side. Only the auto layout moves
// between them on a resize; a pinned layout keeps its frame at any size, and
// so does auto on a device named as a phone (frameLayout), so either reports
// no frame and nothing is announced. A phone's keyboard going up and down is
// a resize every time, and a notice on each would be noise.
//
// The panels are read off splitWidths, the same call the frame is drawn
// from, rather than off tight: a short terminal is tight at a hundred
// columns and still draws two panels.
func (m *Model) layoutFrame() string {
	if normalizeLayout(m.frameLayout()) != layoutAuto || m.width == 0 {
		return ""
	}
	if _, right := m.splitWidths(); right > 0 {
		return "two panels"
	}
	if m.phoneKeys() {
		return "phone frame"
	}
	return "one panel"
}

// announceLayoutFrame says so on the status bar when a resize moved the board
// to another frame. Turning a phone sideways, pinch-zooming or a keyboard
// coming up changes the size, and a board that silently drops its second panel
// or swaps its key hints reads as something having broken. It names the size
// that decided it and where to pin a layout so it stops moving. A message
// already on the bar wins: it is about something the operator did.
//
// Two panels on a short terminal is the frame a phone in landscape lands in,
// so that notice names the phone layout as the way to keep one panel.
func (m *Model) announceLayoutFrame(before string) {
	after := m.layoutFrame()
	if before == "" || after == "" || after == before || m.errBar.text != "" {
		return
	}
	msg := fmt.Sprintf("%s %d×%d", after, m.width, m.height)
	if key := m.tightCap(keymap.ContextList, keymap.Settings); key != "" {
		msg += " · " + key + " layout"
		if after == "two panels" && m.short() {
			msg += " mobile for a phone"
		}
	}
	m.reportDone(msg)
	m.errBar.frame = msg
}

// frameNoticeOnRule reports whether the status bar holds the layout notice
// and the frame is one panel, where the notice is drawn on the rule over the
// footer. A card floated over the top right of one panel covers the first
// session rows, and the notice comes up exactly when the operator, having
// just turned the phone, is about to tap one.
func (m *Model) frameNoticeOnRule() bool {
	if m.errBar.frame == "" || m.errBar.text != m.errBar.frame || m.bulkLine() != "" {
		return false
	}
	_, right := m.splitWidths()
	return right == 0
}

// frameNoticeRule is the rule over the footer with the layout notice set into
// it, cut to the width with the rule's run filling whatever it leaves.
func (m *Model) frameNoticeRule(width int) string {
	text := " " + textfmt.TruncateWidth(m.statusMessage("✕", "●"), width-2, "…") + " "
	return paint(spliceAtColumn(hrule(width), text, 1), width, backdropHex())
}
