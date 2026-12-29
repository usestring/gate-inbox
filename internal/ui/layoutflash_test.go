package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// Turning a phone or zooming moves an auto board between frames, and the bar
// says which one it landed on and at what size, once per move.
func TestAResizeThatChangesTheFrameNamesIt(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 160, 45

	m.Update(tea.WindowSizeMsg{Width: 48, Height: 25})
	if !strings.Contains(m.errBar.text, "phone frame at 48×25") {
		t.Fatalf("a move to the phone frame was not named: %q", m.errBar.text)
	}
	if !m.errBar.worked() {
		t.Errorf("the frame notice reads as a failure: %q", m.errBar.text)
	}

	m.errBar.text = ""
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 40})
	if m.errBar.text != "" {
		t.Errorf("a resize inside the same frame announced one: %q", m.errBar.text)
	}

	m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	if !strings.Contains(m.errBar.text, "two panels at 160×40") {
		t.Errorf("the move back to two panels was not named: %q", m.errBar.text)
	}
}

// A pinned layout keeps its frame at any size, and a message the operator
// caused stays on the bar.
func TestAPinnedLayoutOrABusyBarAnnouncesNoFrame(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 160, 45
	m.layout = layoutMobile
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 25})
	if m.errBar.text != "" {
		t.Errorf("a pinned layout announced a frame: %q", m.errBar.text)
	}

	m = buildModel(t)
	m.width, m.height = 160, 45
	m.errBar.text = "archived 3 sessions"
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 25})
	if m.errBar.text != "archived 3 sessions" {
		t.Errorf("the frame notice replaced the operator's message: %q", m.errBar.text)
	}
}
