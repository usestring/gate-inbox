package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// A user focused inside triage reads the footer to get out. While the hand-over
// key advances, naming the exits together is what keeps them off it.
func TestTheFocusedFooterSeparatesTheExitsInTriage(t *testing.T) {
	m := shotModel()
	m.width, m.height = 200, 50
	m.mode = modeFocus
	m.triage = true

	footer := ansi.Strip(m.viewFooter())

	if !strings.Contains(footer, "stop triage") {
		t.Errorf("the focused footer never offers a way out of triage:\n%s", footer)
	}
	if !strings.Contains(footer, "skip") {
		t.Errorf("the focused footer does not say ctrl+q advances:\n%s", footer)
	}
	if strings.Contains(footer, `ctrl+q / ctrl+\`) {
		t.Errorf("triage still names the two exits as one, so they read as synonyms:\n%s", footer)
	}
}

// Outside triage they really are synonyms, and splitting them would spend a
// footer row on a distinction that does not exist.
func TestTheFocusedFooterKeepsOneExitOutsideTriage(t *testing.T) {
	m := shotModel()
	m.width, m.height = 200, 50
	m.mode = modeFocus
	m.triage = false

	footer := ansi.Strip(m.viewFooter())

	if !strings.Contains(footer, `ctrl+q / ctrl+\`) {
		t.Errorf("the focused footer lost its combined exit:\n%s", footer)
	}
	if strings.Contains(footer, "stop triage") {
		t.Errorf("a non-triage footer offers to stop triage:\n%s", footer)
	}
}

// A hand-over left unbound in triage leaves no key behind it, so the footer
// keeps its exits on one row rather than printing a walk with an empty key
// beside it.
func TestUnbindingTheHandOverKeyLeavesOneExitRow(t *testing.T) {
	m := shotModel()
	m.width, m.height = 200, 50
	m.mode = modeFocus
	m.triage = true
	m.keys, _ = m.km().Rebind(keymap.ContextFocus, keymap.HandOver, nil)
	if key := m.fullCap(keymap.ContextFocus, keymap.HandOver); key != "" {
		t.Fatalf("the hand-over key is still %q after unbinding it", key)
	}

	footer := ansi.Strip(m.viewFooter())

	if !strings.Contains(footer, `ctrl+q / ctrl+\`) {
		t.Errorf("the footer lost its exit row:\n%s", footer)
	}
	if strings.Contains(footer, "skip to next") {
		t.Errorf("the footer names a walk with no key to press:\n%s", footer)
	}
}
