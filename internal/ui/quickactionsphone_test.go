package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// On a phone the palette gives its rows to the labels: no key column, no
// `—` for the actions with no key, and the foot on one line.
func TestPhoneQuickActionsGiveTheRowToTheLabel(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openQuickActions() })
	frame := ansi.Strip(m.lastFrame)
	if strings.Contains(frame, " — ") {
		t.Errorf("the phone palette still prints a key column of —:\n%s", frame)
	}
	if strings.Count(frame, "❯") != 1 {
		t.Errorf("the phone palette draws %d cursors, want 1:\n%s", strings.Count(frame, "❯"), frame)
	}
	if m.modalHit.hintN != 1 {
		t.Errorf("the foot takes %d rows, want 1:\n%s", m.modalHit.hintN, frame)
	}
	// The labels the desk cut at about twenty cells now run past it.
	for _, want := range []string{"enter the next waiting", "previous pane in list"} {
		if !strings.Contains(frame, want) {
			t.Errorf("%q is cut on the phone palette:\n%s", want, frame)
		}
	}
}

// The "… N more" tail is a page turn.
func TestTappingTheQuickActionsTailPages(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openQuickActions() })
	tapModalText(t, m, "more, type to narrow")
	if m.actions.cursor == 0 || m.mode != modeQuickActions {
		t.Fatalf("the tail tap left the cursor at %d in mode %v", m.actions.cursor, m.mode)
	}
}

func TestShortCap(t *testing.T) {
	for cap, want := range map[string]string{"ctrl+g": "^g", "ctrl+alt+y": "ctrl+alt+y", "alt+z": "alt+z", "": ""} {
		if got := shortCap(cap); got != want {
			t.Errorf("shortCap(%q) = %q, want %q", cap, got, want)
		}
	}
}
