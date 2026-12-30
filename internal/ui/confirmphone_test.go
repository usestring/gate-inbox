package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// raiseKill puts the kill dialog up for a fresh session on a terminal of the
// given size.
func raiseKill(t *testing.T, width, height int) *Model {
	t.Helper()
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.width, m.height = width, height
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("x did not raise the dialog; mode is %v", m.mode)
	}
	return m
}

// On a phone the kill dialog does not take Enter as yes, so a double Enter
// (run the action, then confirm) leaves it up. y still kills, and the hint
// leads with the way out and names only y.
func TestAPhoneKillIsNotAnsweredByEnter(t *testing.T) {
	m := raiseKill(t, phoneCols, phoneRows)

	view := ansi.Strip(m.viewConfirm())
	if strings.Contains(view, "↵") {
		t.Errorf("the phone's kill dialog still offers Enter:\n%s", view)
	}
	if c, y := strings.Index(view, "cancel"), strings.Index(view, "y kill"); c < 0 || y < 0 || c > y {
		t.Errorf("the phone's kill dialog does not lead with cancel:\n%s", view)
	}

	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.applyCmd(t, cmd)
	if m.mode != modeConfirmDelete || archived(t, m, "alpha") {
		t.Fatalf("Enter answered the phone's kill dialog: mode %v", m.mode)
	}

	answerDialog(t, m)
	if !archived(t, m, "alpha") {
		t.Fatalf("y did not kill on a phone; bar says %q", m.errBar.text)
	}
}

// The desk keeps Enter as yes.
func TestADeskKillTakesEnter(t *testing.T) {
	m := raiseKill(t, 200, 50)
	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.applyCmd(t, cmd)
	if !archived(t, m, "alpha") {
		t.Fatalf("Enter did not kill on the desk; mode %v, bar %q", m.mode, m.errBar.text)
	}
}
