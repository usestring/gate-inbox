package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Below sixty columns a dialog takes the screen's width with a one-column
// pad, so Settings reads its longest label whole.
func TestAPhoneCardTakesTheWidth(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openSettings() })
	if got := m.cardWidth(); got != m.width {
		t.Errorf("the phone card is %d wide on a %d-column screen", got, m.width)
	}
	if got := cardInnerWidth(m.cardWidth()); got != m.width-4 {
		t.Errorf("the phone card's body is %d wide, want %d", got, m.width-4)
	}
	frame := ansi.Strip(m.frame())
	for _, label := range []string{"ask before killing", "ask before restarting", "on leaving a session"} {
		if !strings.Contains(frame, label) {
			t.Errorf("Settings cut %q on a phone:\n%s", label, frame)
		}
	}
	if got := helpCardWidth(m.width); got != m.width {
		t.Errorf("the phone key map is %d wide on a %d-column screen", got, m.width)
	}

	m.width = 120
	if got := m.cardWidth(); got != 64 {
		t.Errorf("the desk card is %d wide, want 64", got)
	}
	if got := cardInnerWidth(64); got != 64-2-6 {
		t.Errorf("the desk card lost its padding: body %d", got)
	}
}

// On a phone the form's CLI field is one row until it is the field being
// changed, so the name, prompt and directory are on screen.
func TestThePhoneFormFoldsItsCLIGrid(t *testing.T) {
	m := phoneModal(t, func(m *Model) { m.openForm() })
	m.form.focus = fieldName
	if got := strings.Count(m.viewToolField(), "\n"); got != 0 {
		t.Errorf("the unfocused phone CLI field is %d rows", got+1)
	}
	m.form.focus = fieldTool
	if got := strings.Count(m.viewToolField(), "\n"); got == 0 {
		t.Errorf("the focused CLI field did not open its grid")
	}
}
