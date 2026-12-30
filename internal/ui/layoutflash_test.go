package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Turning a phone or zooming moves an auto board between frames, and the bar
// says which one it landed on and at what size, once per move.
func TestAResizeThatChangesTheFrameNamesIt(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 160, 45

	m.Update(tea.WindowSizeMsg{Width: 48, Height: 25})
	if !strings.Contains(m.errBar.text, "phone frame 48×25") {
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
	if !strings.Contains(m.errBar.text, "two panels 160×40") {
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

// A phone in landscape is a hundred columns and twenty rows: tight, because
// it is short, but drawn as two panels. The notice names what is drawn, and
// points at the phone layout that keeps one panel.
func TestALandscapeResizeNamesTwoPanels(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 48, 25
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	if !strings.Contains(m.errBar.text, "two panels 100×20") {
		t.Fatalf("landscape was not named as the two panels it draws: %q", m.errBar.text)
	}
	if !strings.Contains(m.errBar.text, "mobile for a phone") {
		t.Errorf("a short two-panel frame did not offer the phone layout: %q", m.errBar.text)
	}
}

// A device named as a phone gets the phone frame on auto at any width, so
// turning it sideways or zooming out keeps one panel and phone hints, and the
// keyboard going up and down announces nothing.
func TestAPhoneDeviceKeepsThePhoneFrameAtAnyWidth(t *testing.T) {
	m := buildModel(t)
	m.themeDevice = "device:phone"
	m.layout = layoutAuto
	for _, size := range [][2]int{{48, 25}, {48, 45}, {60, 30}, {100, 20}, {160, 45}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		if _, right := m.splitWidths(); right != 0 {
			t.Errorf("%dx%d: a phone device drew two panels", size[0], size[1])
		}
		if !m.phoneKeys() || !m.tight() {
			t.Errorf("%dx%d: a phone device lost the phone frame: phoneKeys=%v tight=%v",
				size[0], size[1], m.phoneKeys(), m.tight())
		}
		if m.errBar.text != "" {
			t.Errorf("%dx%d: a phone device announced a frame: %q", size[0], size[1], m.errBar.text)
		}
	}
	if m.layout != layoutAuto {
		t.Errorf("the stored layout moved off auto: %q", m.layout)
	}

	m.themeDevice = "device:desk"
	m.width, m.height = 160, 45
	if _, right := m.splitWidths(); right == 0 {
		t.Errorf("a device not named as a phone lost its second panel")
	}
}

// On one panel the notice is set into the rule over the footer, so it covers
// no session row.
func TestTheFrameNoticeSitsOnTheRuleInOnePanel(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 160, 45
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 25})
	if m.statusToast() != nil {
		t.Errorf("the frame notice still floats over the list")
	}
	rows := strings.Split(ansi.Strip(m.frame()), "\n")
	rule := rows[len(rows)-1-m.footerRows()]
	if !strings.Contains(rule, "phone frame 48×25") {
		t.Errorf("the rule over the footer does not carry the notice: %q", rule)
	}

	m.errBar.text = "archived 3 sessions"
	if m.statusToast() == nil {
		t.Errorf("another message lost its card")
	}
}
