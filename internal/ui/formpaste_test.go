package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// A bracketed paste into the new-session form lands in the focused field:
// the prompt keeps its lines, a one-line field takes them joined by a space,
// and neither keeps the trailing newline a phone's clipboard carries.
func TestAPasteLandsInTheFormsFocusedField(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	paste := tea.PasteMsg{Content: "fix the bug\r\nthen add tests\n"}

	focusFormField(t, m, fieldPrompt, "fieldPrompt")
	m.Update(paste)
	if got, want := m.form.prompt.input.Value(), "fix the bug\nthen add tests"; got != want {
		t.Fatalf("prompt = %q, want %q", got, want)
	}

	focusFormField(t, m, fieldName, "fieldName")
	m.Update(paste)
	if got, want := m.form.name.Value(), "fix the bug then add tests"; got != want {
		t.Fatalf("name = %q, want %q", got, want)
	}
	if m.mode != modeForm {
		t.Fatalf("the paste left the form: mode %v", m.mode)
	}
}
