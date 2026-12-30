package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

// replyRow is the frame row and column the reply bar's text starts at.
func replyRow(t *testing.T, m *Model, text string) (int, int) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.lastFrame), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			return y, textfmt.Width(line[:i])
		}
	}
	t.Fatalf("%q is not on the frame:\n%s", text, ansi.Strip(m.lastFrame))
	return 0, 0
}

// A tap in the gap between two reply names arms the nearer one rather than
// doing nothing.
func TestATapBetweenRepliesArmsTheNearest(t *testing.T) {
	m, _ := restingPhone(t)
	y, x := replyRow(t, m, "continue · yes")
	gap := x + textfmt.Width("continue ·")
	m.handleMouse(tea.MouseClickMsg{X: gap, Y: y, Button: tea.MouseLeft})
	if m.replyArm.key == "" {
		t.Fatal("a tap in the gap between replies armed nothing")
	}
}

// A tap one row under the reply row, where nothing else is, arms the reply
// above it.
func TestATapJustUnderTheReplyRowArmsIt(t *testing.T) {
	m, _ := restingPhone(t)
	y, x := replyRow(t, m, "continue · yes")
	m.handleMouse(tea.MouseClickMsg{X: x + 1, Y: y + 1, Button: tea.MouseLeft})
	if m.replyArm.key != "t" {
		t.Fatalf("a tap a row under continue armed %q, want t", m.replyArm.key)
	}
}

// A row that is a target of its own keeps its taps.
func TestSlackNeverTakesATargetsOwnTap(t *testing.T) {
	h := railHitMap{x: 0, width: 40, links: make([]string, 3), sessions: []string{"", "s", ""},
		replies: map[int][]replySpan{2: {{from: 0, to: 5, key: "y"}}}}
	if got := h.slackRow(1, 1); got != 1 {
		t.Fatalf("a session row's tap went to row %d", got)
	}
	h.sessions[1] = ""
	if got := h.slackRow(1, 1); got != 2 {
		t.Fatalf("a blank row over the reply row went to row %d, want 2", got)
	}
	h.choices = map[int]int{0: 1}
	if got := h.slackRow(1, 1); got != 1 {
		t.Fatalf("a blank row between two targets was guessed to row %d", got)
	}
}
