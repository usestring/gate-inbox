package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// A phone's SSH client has no byte for ctrl+. and no key for §, so a focused
// footer that leads with the hand-over names a key that does nothing there,
// and at 48 columns it pushes the way back to the manager off the row. On a
// phone the footer leads with the exit instead, and names the walk on alt+>
// whether or not a triage is running.
func TestAPhoneFocusedFooterLeadsWithTheWayBack(t *testing.T) {
	// macOS draws alt+> as ⌥>.
	t.Cleanup(keymap.UseOSForTests("linux"))
	for _, triage := range []bool{false, true} {
		m := shotModel()
		m.width, m.height = phoneCols, phoneRows
		m.mode = modeFocus
		m.triage = triage

		footer := ansi.Strip(m.viewFooter())

		if strings.Contains(footer, "ctrl+.") || strings.Contains(footer, "§") {
			t.Errorf("triage=%v: the phone footer names a key a phone cannot send:\n%s", triage, footer)
		}
		first := strings.SplitN(strings.TrimSpace(footer), "\n", 2)[0]
		if !strings.Contains(first, "ctrl+q") {
			t.Errorf("triage=%v: the footer's first row does not name ctrl+q:\n%s", triage, footer)
		}
		if !strings.Contains(footer, "alt+> next") {
			t.Errorf("triage=%v: the footer does not name the walk on alt+>:\n%s", triage, footer)
		}
	}
}

// With on-leaving set to next, ctrl+q itself walks, so a phone keeps the walk.
func TestAPhoneKeepsTheWalkWhenLeavingWalks(t *testing.T) {
	m := shotModel()
	m.width, m.height = phoneCols, phoneRows
	m.mode = modeFocus
	m.leaveMode = leaveToNext

	footer := ansi.Strip(m.viewFooter())

	if !strings.Contains(footer, "ctrl+q skip to next") {
		t.Errorf("the walk on ctrl+q is not named on a phone:\n%s", footer)
	}
}

// A desk keeps the hand-over key first: it has a keyboard that sends ctrl+.
func TestADeskFocusedFooterStillNamesTheHandOver(t *testing.T) {
	m := shotModel()
	m.width, m.height = 200, 50
	m.mode = modeFocus
	m.triage = true

	if footer := ansi.Strip(m.viewFooter()); !strings.Contains(footer, "ctrl+. skip to next") {
		t.Errorf("the desk footer lost the hand-over key:\n%s", footer)
	}
}

// The list's "more" is the peek on ctrl+/, which a phone cannot send and which
// a terminal without key releases shows for half a second. A phone names the
// key map instead.
func TestAPhoneListFooterNamesTheKeyMapForMore(t *testing.T) {
	m := undecidedFleet(t, 10, phoneCols, phoneRows)
	frame := ansi.Strip(m.frame())
	help := m.tightCap(keymap.ContextList, keymap.Help)
	if help == "" {
		t.Fatal("help is unbound in the default map")
	}
	if !strings.Contains(frame, help+" more") {
		t.Errorf("the phone footer does not name %s for more:\n%s", help, frame)
	}
	if strings.Contains(frame, "^/") {
		t.Errorf("the phone footer still names ctrl+/:\n%s", frame)
	}

	wide := undecidedFleet(t, 10, 200, 50)
	if !strings.Contains(ansi.Strip(wide.frame()), "^/ more") {
		t.Error("a desk footer lost the peek")
	}
}

// The mobile layout asks for phone keys at any width; desktop never does.
func TestPhoneKeysFollowTheLayoutSetting(t *testing.T) {
	m := shotModel()
	for _, tc := range []struct {
		layout string
		width  int
		want   bool
	}{
		{layoutAuto, phoneCols, true},
		{layoutAuto, 200, false},
		{layoutBoard, phoneCols, true},
		{layoutMobile, 200, true},
		{layoutDesktop, phoneCols, false},
	} {
		m.layout, m.width = tc.layout, tc.width
		if got := m.phoneKeys(); got != tc.want {
			t.Errorf("layout %s at %d columns: phoneKeys %v, want %v", tc.layout, tc.width, got, tc.want)
		}
	}
}
