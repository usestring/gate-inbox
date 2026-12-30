package ui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// esc closes the search field and keeps its filter, which is the design: a
// key meant to back out must not read as sessions gone missing. On a phone
// that left a list showing `no matches` with no tap that clears it, and
// clearing took ctrl+f, ctrl+u and esc, one of them a chord that varies by
// client. So in the phone frame closing the field says the filter is kept,
// and esc pressed again on the list clears it.

// keptFilterNote is the status line the phone gets when esc keeps a filter.
const keptFilterNote = "filter kept · esc again clears it"

// noteKeptFilter says so when esc has closed the field over a filter, on a
// phone.
func (m *Model) noteKeptFilter() {
	if m.search != "" && m.phoneKeys() {
		m.errBar.text = keptFilterNote
	}
}

// escKeptFilter clears a kept filter on a phone's esc from the list. esc has
// no default list binding; a map that gives it one keeps it.
func (m *Model) escKeptFilter(msg tea.KeyMsg) (tea.Cmd, bool) {
	if msg.String() != "esc" || m.search == "" || !m.phoneKeys() {
		return nil, false
	}
	if _, bound := m.action(keymap.ContextList, msg); bound {
		return nil, false
	}
	if m.errBar.text == keptFilterNote {
		m.errBar.text = ""
	}
	return m.clearSearch(), true
}
