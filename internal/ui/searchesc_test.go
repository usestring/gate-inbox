package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// On a phone, esc keeps the filter and says so, and esc again on the list
// clears it and brings the sessions back.
func TestAPhoneEscAgainClearsAKeptFilter(t *testing.T) {
	m := searchModel()
	m.poller = &poller{}
	m.width, m.height = phoneCols, phoneRows
	all := len(m.rows)
	m.Update(key("ctrl+f"))
	m.Update(tea.PasteMsg{Content: "no such session"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.searching || m.search == "" {
		t.Fatalf("the first esc should close the field and keep the filter: searching=%v query=%q", m.searching, m.search)
	}
	if m.errBar.text != keptFilterNote {
		t.Fatalf("the kept filter is not named: %q", m.errBar.text)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.search != "" || len(m.rows) != all {
		t.Fatalf("esc again left query=%q with %d rows, want %d", m.search, len(m.rows), all)
	}
	if m.errBar.text == keptFilterNote {
		t.Fatal("the note outlived the filter")
	}
}

// The desk keeps its filter on a second esc, as it always has.
func TestADeskEscKeepsTheFilter(t *testing.T) {
	m := searchModel()
	m.poller = &poller{}
	m.width, m.height = 200, 50
	m.Update(key("ctrl+f"))
	m.Update(tea.PasteMsg{Content: "api"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.search != "api" || m.errBar.text == keptFilterNote {
		t.Fatalf("the desk's esc changed: query=%q bar=%q", m.search, m.errBar.text)
	}
}
