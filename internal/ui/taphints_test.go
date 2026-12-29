package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

func TestHintAtFindsTheCapUnderTheTap(t *testing.T) {
	caps := map[string]string{"ctrl+q": "ctrl+q", `ctrl+\`: `ctrl+\`, "ctrl+x": "ctrl+x", "^p": "ctrl+p", "↵": "enter"}
	line := `  Focused   ctrl+q / ctrl+\ back to manager  ctrl+x kill`
	col := func(s string) int { return textfmt.Width(line[:strings.Index(line, s)]) }
	for _, tc := range []struct {
		x    int
		want string
		ok   bool
	}{
		{col("ctrl+q"), "ctrl+q", true},
		{col("ctrl+q") + 2, "ctrl+q", true},
		{col(`ctrl+\`) + 1, `ctrl+\`, true},
		{col("manager"), `ctrl+\`, true},
		{col("kill"), "ctrl+x", true},
		{col("Focused"), "", false},
		{col("manager") + len("manager") + 1, "", false},
	} {
		hit, ok := hintAt(line, tc.x, caps)
		if ok != tc.ok || hit.key != tc.want {
			t.Errorf("tap at %d: got %q ok=%v, want %q ok=%v", tc.x, hit.key, ok, tc.want, tc.ok)
		}
	}

	// A cap inside a word is not a hint: "p" in "priority" is no key.
	quiet := `  Session   ^p priority high  ↵ focus`
	hit, ok := hintAt(quiet, textfmt.Width(quiet[:strings.Index(quiet, "focus")]), caps)
	if !ok || hit.key != "enter" {
		t.Errorf("tap on focus pressed %q ok=%v, want enter", hit.key, ok)
	}
}

func TestKeyPressForSpellsTheKeyBack(t *testing.T) {
	for _, name := range []string{"ctrl+q", `ctrl+\`, "alt+y", "enter", "esc", "f3", "j", "G", "ctrl+alt+s"} {
		press, ok := keyPressFor(name)
		if !ok {
			t.Errorf("%q: no press", name)
			continue
		}
		if got := press.String(); got != name {
			t.Errorf("%q spells back as %q", name, got)
		}
	}
	if _, ok := keyPressFor("banana"); ok {
		t.Error("a word that is not a key made a press")
	}
}

// focusedPhone is a phone-sized board focused on a session, painted once so
// a tap has a frame to read.
func focusedPhone(t *testing.T) *Model {
	t.Helper()
	return focusedAt(t, phoneCols, phoneRows)
}

func focusedAt(t *testing.T, width, height int) *Model {
	t.Helper()
	m := buildModel(t)
	createSession(t, m, "pinned", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.width, m.height = width, height
	m.mode = modeFocus
	m.lastFrame = m.frame()
	return m
}

// tapOn clicks the first cell of text on the frame's footer and reports
// whether the text was there to click.
func tapOn(t *testing.T, m *Model, text string) bool {
	t.Helper()
	lines := strings.Split(ansi.Strip(m.lastFrame), "\n")
	for y := len(lines) - 1; y >= m.height-m.footerRows(); y-- {
		if i := strings.Index(lines[y], text); i >= 0 {
			x := textfmt.Width(lines[y][:i])
			m.handleMouse(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			return true
		}
	}
	return false
}

// On a phone the way back from a focused session is a tap on its hint.
func TestTappingTheExitHintLeavesTheSession(t *testing.T) {
	m := focusedPhone(t)
	if !tapOn(t, m, "back to manager") {
		t.Fatalf("no exit hint on the phone footer:\n%s", ansi.Strip(m.lastFrame))
	}
	if m.mode == modeFocus {
		t.Fatal("tapping the exit hint left the session focused")
	}
}

// A tap is a coarse gesture, so it never kills a session.
func TestATapNeverKills(t *testing.T) {
	m := focusedAt(t, 200, 50)
	if !tapOn(t, m, "kill") {
		t.Fatalf("no kill hint on the focused footer:\n%s", ansi.Strip(m.lastFrame))
	}
	if m.mode != modeFocus {
		t.Fatal("tapping kill left focus")
	}
	if !strings.Contains(m.errBar.text, "a tap does not run") {
		t.Fatalf("the refusal was not said: %q", m.errBar.text)
	}
}

// A tap off every hint presses nothing.
func TestATapOnBlankFooterPressesNothing(t *testing.T) {
	m := focusedPhone(t)
	lines := strings.Split(ansi.Strip(m.lastFrame), "\n")
	y := m.height - m.footerRows()
	m.handleMouse(tea.MouseClickMsg{X: textfmt.Width(lines[y]) + 1, Y: y, Button: tea.MouseLeft})
	if m.mode != modeFocus {
		t.Fatal("a tap past the last hint left the session")
	}
}

// The list's "more" opens the key map from a tap.
func TestTappingMoreOpensTheKeyMap(t *testing.T) {
	m := undecidedFleet(t, 10, phoneCols, phoneRows)
	m.lastFrame = m.frame()
	if !tapOn(t, m, "more") {
		t.Fatalf("no more hint on the phone footer:\n%s", ansi.Strip(m.lastFrame))
	}
	if m.mode != modeHelp {
		t.Fatalf("tapping more left the board in mode %v", m.mode)
	}
}
