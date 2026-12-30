package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// pasteIntoForm puts a paste into the new-session form's focused text field.
// The prompt is the field a phone most wants to paste into, since a long
// first task is pasted rather than typed on a phone keyboard, and it keeps
// the paste's lines. A one-line field (name, model, directory) takes the
// lines joined with a space. Fields that are pickers rather than text take
// nothing, as they take no typed text either.
func (m *Model) pasteIntoForm(msg tea.PasteMsg) tea.Cmd {
	var cmd tea.Cmd
	switch m.form.focus {
	case fieldPrompt:
		text := strings.ReplaceAll(msg.Content, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			lines[i] = cleanText(strings.ReplaceAll(line, "\t", " "))
		}
		text = strings.TrimRight(strings.Join(lines, "\n"), "\n")
		cmd = m.form.prompt.updateInput(tea.PasteMsg{Content: text})
	case fieldName:
		m.form.name, cmd = m.form.name.Update(oneLinePaste(msg))
	case fieldModel:
		before := m.form.model.Value()
		m.form.model, cmd = m.form.model.Update(oneLinePaste(msg))
		if m.form.model.Value() != before {
			m.form.modelSet = true
		}
	case fieldDir:
		m.form.dir, cmd = m.form.dir.Update(oneLinePaste(msg))
		m.form.dirAuto = false
		m.pathSugg.recompute(m.form.dir.Value())
	}
	return cmd
}

// oneLinePaste is a paste with its line breaks and tabs turned to spaces and
// its ends trimmed, for a field that holds one line: a trailing newline a
// phone's clipboard often carries must not become a stray space.
func oneLinePaste(msg tea.PasteMsg) tea.PasteMsg {
	text := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ").Replace(msg.Content)
	return tea.PasteMsg{Content: cleanText(strings.TrimSpace(text))}
}
