package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
)

// On a phone the focused footer is the way out and the walk, in that order,
// and both fit the 48-column row the docs promise them on.
func TestThePhoneFocusFooterNamesBackAndNext(t *testing.T) {
	// macOS draws alt+> as ⌥>.
	t.Cleanup(keymap.UseOSForTests("linux"))
	m := buildModel(t)
	m.width, m.height = 48, 25
	m.mode = modeFocus
	footer := ansi.Strip(m.viewFooter())
	for _, want := range []string{"ctrl+q back", "alt+> next"} {
		if !strings.Contains(footer, want) {
			t.Errorf("the phone focus footer lost %q:\n%s", want, footer)
		}
	}
	if strings.Contains(footer, `ctrl+\`) || strings.Contains(footer, "back to manager") {
		t.Errorf("the phone focus footer still spells the desk's exits:\n%s", footer)
	}
	if strings.Index(footer, "ctrl+q") > strings.Index(footer, "alt+>") {
		t.Errorf("the way out does not lead:\n%s", footer)
	}

	m.width = 200
	if footer := ansi.Strip(m.viewFooter()); !strings.Contains(footer, "back to manager") {
		t.Errorf("the desk focus footer changed:\n%s", footer)
	}
}

// A phone's session footer leads with open, new and find, and leaves the
// one-tap priority change to its key.
func TestThePhoneRowFooterLeadsWithOpenNewFind(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "one", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.width, m.height = 48, 25
	m.selectSessionRow(t, "one")
	row := m.defaultRowLegend()
	if len(row.pairs) < 3 {
		t.Fatalf("the phone row has too few hints: %v", row.pairs)
	}
	enter := "focus"
	if !m.enterFocuses() {
		enter = "attach"
	}
	want := []string{enter, "new", "find"}
	for i, text := range want {
		if row.pairs[i][1] != text {
			t.Errorf("hint %d is %q, want %q: %v", i, row.pairs[i][1], text, row.pairs)
		}
	}
	for _, pair := range row.pairs {
		if strings.HasPrefix(pair[1], "priority") {
			t.Errorf("the phone row still offers the one-tap priority change: %v", row.pairs)
		}
	}

	m.width, m.height = 200, 50
	if row := m.defaultRowLegend(); !strings.HasPrefix(row.pairs[0][1], "priority") {
		t.Errorf("the desk row lost its leading priority: %v", row.pairs)
	}
}

// With the hotkey menu open on a phone, the reply row carries each snippet's
// letter, and the footer keeps the way to close the menu.
func TestThePhoneHotkeyMenuShowsItsLetters(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "one", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.width, m.height = 48, 25
	for i := range m.sessions {
		m.sessions[i].Status = status.Idle
	}
	m.rebuildRows()
	m.selectSessionRow(t, "one")
	m.snips = snippets.Set{Snippets: []snippets.Snippet{{Key: "y", Text: "yes"}, {Key: "t", Text: "continue"}}}
	m.quick.active = true
	line, ok := m.replyBarLine(m.railWidth())
	if !ok {
		t.Fatal("an idle session on a phone has no reply row")
	}
	if text := ansi.Strip(line.text); !strings.Contains(text, "y yes") || !strings.Contains(text, "t continue") {
		t.Errorf("the reply row does not letter its snippets: %q", text)
	}
	if footer := ansi.Strip(m.viewFooter()); !strings.Contains(footer, "esc close") {
		t.Errorf("the phone hotkey footer lost esc:\n%s", footer)
	}
}
