package ui

// The phone frame's chrome gives its rows back. At 48x25 the frame spent five
// of its rows on chrome before this: a top rule, a rule over the machine line,
// the line, the rule under it and the footer. The screen's own edge is the top
// rule, and a machine line painted as a band of its own tone needs no rules
// around it, so the list gets two more rows, the keyboard-up case most.

// phoneBand reports whether the rail is laid out for a phone: the phone's keys
// on a single panel. There the machine line is a band with no rule over it,
// and the ask card and reply row ride under the list rather than at the foot.
func (m *Model) phoneBand() bool {
	if m.width <= 0 || !m.phoneKeys() {
		return false
	}
	_, right := m.splitWidths()
	return right == 0
}

// bareTop reports whether the one-panel phone frame draws no top rule. The
// rule carries nothing on the list there, except the count of sessions waiting
// on other machines, which keeps it. Focus keeps its rule, since that rule is
// the pane's title and its way back, and so does every screen drawn in the
// content column (the cleared pane, a review page).
func (m *Model) bareTop() bool {
	if !m.phoneBand() || m.ringed() || m.mode == modeCleared || m.reviewPageOpen() {
		return false
	}
	return m.remoteWaitingHint() == ""
}
