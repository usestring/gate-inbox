package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// phoneList is a phone-sized list long enough to scroll, painted once.
func phoneList(t *testing.T, n int) *Model {
	t.Helper()
	m := buildModel(t)
	dir := t.TempDir()
	for i := range n {
		createSession(t, m, fmt.Sprintf("s%02d", i), dir, "")
	}
	m.applyCmd(t, m.refreshCmd())
	m.width, m.height = phoneCols, phoneRows
	m.settleCursor(0)
	m.listTop = listAnchor{}
	m.lastFrame = m.frame()
	return m
}

// cursorOnFrame reports whether the cursor's session name is drawn.
func cursorOnFrame(m *Model) bool {
	sess, ok := m.selected()
	return ok && strings.Contains(ansi.Strip(m.lastFrame), sess.Name)
}

// A swipe on the phone list scrolls it, and the cursor stays on screen.
func TestASwipeScrollsThePhoneList(t *testing.T) {
	m := phoneList(t, 30)
	if !strings.Contains(ansi.Strip(m.lastFrame), "more") {
		t.Fatalf("the list does not overflow:\n%s", ansi.Strip(m.lastFrame))
	}
	top := m.listTopIndex()
	for range 4 {
		m.handleMouse(tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
		m.lastFrame = m.frame()
		if !cursorOnFrame(m) {
			t.Fatalf("the cursor left the screen:\n%s", ansi.Strip(m.lastFrame))
		}
	}
	if m.listTopIndex() <= top {
		t.Fatalf("four notches down left the top at %d (was %d)", m.listTopIndex(), top)
	}
	down := m.listTopIndex()
	m.handleMouse(tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelUp})
	m.lastFrame = m.frame()
	if m.listTopIndex() >= down || !cursorOnFrame(m) {
		t.Fatalf("a notch up: top %d (was %d), cursor shown %v", m.listTopIndex(), down, cursorOnFrame(m))
	}
}

// The desk keeps #110: a notch over the rail beside a preview moves nothing.
func TestADeskNotchOverTheRailStillMovesNothing(t *testing.T) {
	m := phoneList(t, 60)
	m.width, m.height = 160, 30
	m.lastFrame = m.frame()
	cursor, top := m.cursor, m.listTopIndex()
	m.handleMouse(tea.MouseWheelMsg{X: 5, Y: 10, Button: tea.MouseWheelDown})
	if m.cursor != cursor || m.listTopIndex() != top {
		t.Fatal("a desk notch over the rail moved the list")
	}
}

// The "↓ N more" counter is a button: a tap turns a page.
func TestTappingMoreTurnsAPage(t *testing.T) {
	m := phoneList(t, 30)
	lines := strings.Split(ansi.Strip(m.lastFrame), "\n")
	for y, line := range lines {
		if moreRow.MatchString(line) && strings.Contains(line, "↓") {
			top := m.listTopIndex()
			m.handleMouse(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseLeft})
			m.lastFrame = m.frame()
			if m.listTopIndex() <= top || !cursorOnFrame(m) {
				t.Fatalf("tap on %q: top %d (was %d)", strings.TrimSpace(line), m.listTopIndex(), top)
			}
			return
		}
	}
	t.Fatalf("no ↓ more counter:\n%s", ansi.Strip(m.lastFrame))
}
