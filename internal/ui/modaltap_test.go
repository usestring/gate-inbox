package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

// phoneModal is a phone-sized board with a modal opened by open, painted
// once so a tap has a frame and a hit map to read.
func phoneModal(t *testing.T, open func(m *Model)) *Model {
	t.Helper()
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	open(m)
	m.lastFrame = m.frame()
	return m
}

// cellOf is the first frame cell holding text, searched from the top.
func cellOf(t *testing.T, m *Model, text string) (int, int) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.lastFrame), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			return textfmt.Width(line[:i]), y
		}
	}
	t.Fatalf("%q is not on the frame:\n%s", text, ansi.Strip(m.lastFrame))
	return 0, 0
}

// tapText clicks the first cell of text on the frame and repaints.
func tapModalText(t *testing.T, m *Model, text string) {
	t.Helper()
	x, y := cellOf(t, m, text)
	tapCell(m, x, y)
}

func tapCell(m *Model, x, y int) {
	m.handleMouse(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m.lastFrame = m.frame()
}

func TestCapKeyAtReadsTheCellUnderTheTap(t *testing.T) {
	for _, tc := range []struct {
		cap  string
		cell int
		want string
	}{
		{"↵", 0, "enter"},
		{"esc", 2, "esc"},
		{"y/↵", 0, "y"},
		{"y/↵", 2, "enter"},
		{"n/esc", 0, "n"},
		{"n/esc", 3, "esc"},
		{"↵/esc", 0, "enter"},
		{"↑↓", 0, "up"},
		{"↑↓", 1, "down"},
		{"←→", 1, "right"},
		{"^s", 0, "ctrl+s"},
		{"tab", 1, "tab"},
		{"A", 0, "A"},
		{"/", 0, "/"},
	} {
		got, ok := capKeyAt(tc.cap, tc.cell)
		if !ok || got != tc.want {
			t.Errorf("capKeyAt(%q, %d) = %q ok=%v, want %q", tc.cap, tc.cell, got, ok, tc.want)
		}
	}
	if got, ok := capKeyAt("type", 0); ok {
		t.Errorf("the word type spelled key %q", got)
	}
}

// On a phone every card carries a ✕ in its title edge, and a tap on it is
// esc: no modal needs the extra-keys bar to leave it.
func TestATapOnTheCardCloseLeavesTheModal(t *testing.T) {
	for name, open := range map[string]func(m *Model){
		"settings":      func(m *Model) { m.openSettings() },
		"quick actions": func(m *Model) { m.openQuickActions() },
		"key map":       func(m *Model) { m.openHelp() },
	} {
		t.Run(name, func(t *testing.T) {
			m := phoneModal(t, open)
			if !m.modalHit.ok {
				t.Fatalf("no card was recorded:\n%s", ansi.Strip(m.lastFrame))
			}
			tapModalText(t, m, "✕")
			if m.mode != modeList {
				t.Fatalf("the ✕ left mode %v", m.mode)
			}
		})
	}
}

// The desk keeps its cards as they were: esc is under a finger there.
func TestDeskCardsDrawNoClose(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 160, 50
	m.openSettings()
	frame := m.frame()
	if !m.modalHit.ok || m.modalHit.closeX >= 0 {
		t.Fatalf("a desk card set a close target: %+v", m.modalHit)
	}
	if title := ansi.Strip(strings.Split(frame, "\n")[m.modalHit.y]); strings.Contains(title, "✕") {
		t.Fatalf("a desk card drew the phone's ✕: %q", title)
	}
}

// A hint in a card's foot is a button, the way the footer's are.
func TestATapOnACardHintPressesItsKey(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openQuickActions() })
	tapModalText(t, m, "esc close")
	if m.mode != modeList {
		t.Fatalf("tapping esc close left mode %v", m.mode)
	}
}

// A tap outside a browsing card dismisses it; outside a form it does not,
// since a form holds what was typed.
func TestATapOutsideTheCard(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openHelp() })
	tapCell(m, 0, 0)
	if m.mode != modeList && m.modalHit.y > 0 {
		t.Fatalf("a tap above the key map left mode %v", m.mode)
	}

	m = phoneModal(t, func(m *Model) { m.openQuickActions() })
	tapCell(m, m.modalHit.x+1, m.modalHit.y+m.modalHit.height)
	if m.mode != modeList {
		t.Fatalf("a tap below quick actions left mode %v", m.mode)
	}
}

// A tap on a quick action selects it, and a second tap runs it.
func TestTappingAQuickActionSelectsThenRuns(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openQuickActions() })
	rows := m.modalHit.rows
	if len(rows.items) < 3 {
		t.Fatalf("quick actions registered %d rows:\n%s", len(rows.items), ansi.Strip(m.lastFrame))
	}
	y := m.modalHit.bodyY + 4
	want := rows.items[4]
	tapCell(m, m.modalHit.x+6, y)
	if m.actions.cursor != want || m.mode != modeQuickActions {
		t.Fatalf("tap picked %d in mode %v, want %d", m.actions.cursor, m.mode, want)
	}
	tapCell(m, m.modalHit.x+6, y)
	if m.mode == modeQuickActions {
		t.Fatalf("a second tap on the picked action did not run it:\n%s", ansi.Strip(m.lastFrame))
	}
}

// Settings rows are targets: a tap selects, and a tap on the selected row
// steps its value.
func TestTappingASettingsRow(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openSettings() })
	before := m.settings.field
	// Walk the body top down, not the map: a map's order is random, and it
	// once landed on the row under "more below" (a page turn, not a row) or on
	// one with nothing to step to.
	frame := strings.Split(ansi.Strip(m.lastFrame), "\n")
	line, field := -1, 0
	for l := 0; l < m.modalHit.bodyN && line < 0; l++ {
		f, ok := m.modalHit.rows.items[l]
		y := m.modalHit.bodyY + l
		if !ok || f == before || settingsTapAgain(f)(0, "") != "right" || y >= len(frame) {
			continue
		}
		if text := frame[y]; strings.Contains(text, "◂") && !strings.Contains(text, "more") && !strings.Contains(text, "(no ") {
			line, field = l, f
		}
	}
	if line < 0 {
		t.Fatalf("no settings row to tap:\n%s", ansi.Strip(m.lastFrame))
	}
	y := m.modalHit.bodyY + line
	tapCell(m, m.modalHit.x+8, y)
	if m.settings.field != field {
		t.Fatalf("tap on body line %d selected field %d, want %d", line, m.settings.field, field)
	}
	rowBefore := m.settingsRows(false)[field]
	// The window may have moved to centre the new row: find it again.
	for l, f := range m.modalHit.rows.items {
		if f == field {
			y = m.modalHit.bodyY + l
		}
	}
	tapCell(m, m.modalHit.x+8, y)
	if m.mode != modeSettings {
		t.Fatalf("the second tap left settings for mode %v", m.mode)
	}
	if m.settingsRows(false)[field] == rowBefore {
		t.Fatalf("the second tap did not change field %d: %q", field, ansi.Strip(rowBefore))
	}
}

// A wheel notch steps a card the way an arrow does.
func TestAWheelNotchStepsTheCard(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openSettings() })
	before := m.settings.field
	m.handleMouse(tea.MouseWheelMsg{X: 20, Y: 12, Button: tea.MouseWheelDown})
	if m.settings.field == before {
		t.Fatal("a wheel notch down left the settings cursor where it was")
	}

	m = phoneModal(t, func(m *Model) { m.openHelp() })
	for range 5 {
		m.handleMouse(tea.MouseWheelMsg{X: 20, Y: 12, Button: tea.MouseWheelDown})
	}
	m.lastFrame = m.frame()
	if m.help.scroll == 0 && m.help.cursor == 0 {
		t.Fatal("five notches did not move the key map")
	}
}

// A confirm cancels by its hint, never by a tap beside it.
func TestATapBesideAConfirmDoesNothing(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.mode = modeConfirmDelete })
	if !m.modalHit.ok {
		t.Skipf("the confirm drew no card here:\n%s", ansi.Strip(m.lastFrame))
	}
	tapCell(m, 0, 0)
	if m.mode != modeConfirmDelete {
		t.Fatalf("a tap beside the confirm left mode %v", m.mode)
	}
}

// A tap on a CLI name in the new-session box picks it, without starting.
func TestTappingACLIInTheNewSessionBoxPicksIt(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openAgentPick() })
	if m.mode != modeAgentPick {
		t.Fatalf("mode %v, want the agent box", m.mode)
	}
	current := m.agentPickName()
	var other string
	for _, name := range m.agentPickMatches() {
		if name != current {
			other = name
			break
		}
	}
	if other == "" {
		t.Skip("one CLI only")
	}
	// The name in the list, not the agent field above it.
	_, fieldY := cellOf(t, m, "agent")
	lines := strings.Split(ansi.Strip(m.lastFrame), "\n")
	for y := fieldY + 1; y < len(lines); y++ {
		if i := strings.Index(lines[y], " "+other+" "); i >= 0 {
			tapCell(m, textfmt.Width(lines[y][:i+1]), y)
			if got := m.agentPickName(); got != other {
				t.Fatalf("tap picked %q, want %q", got, other)
			}
			if m.mode != modeAgentPick {
				t.Fatal("the first tap started a session")
			}
			return
		}
	}
	t.Fatalf("%q is not listed:\n%s", other, ansi.Strip(m.lastFrame))
}

// A tap on a form field focuses it; a tap beside the form keeps it open.
func TestTappingAFormFieldFocusesIt(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openForm() })
	if m.mode != modeForm {
		t.Fatalf("mode %v, want the form", m.mode)
	}
	tapModalText(t, m, "name")
	if m.form.focus != fieldName {
		t.Fatalf("a tap on name focused field %d", m.form.focus)
	}
	tapModalText(t, m, "group")
	if m.form.focus != fieldGroup {
		t.Fatalf("a tap on group focused field %d", m.form.focus)
	}
	tapCell(m, 0, 0)
	if m.mode != modeForm && m.modalHit.y > 0 {
		t.Fatal("a tap beside the form closed it")
	}
}

func TestCapKeyAtReadsFunctionKeys(t *testing.T) {
	if got, ok := capKeyAt("F2", 0); !ok || got != "f2" {
		t.Fatalf("F2 spelled %q ok=%v", got, ok)
	}
}
