package ui

// previewFormDefaults records the build chooser's previewed defaults for the
// card's CLIs (previewDefaults).
func (m *Model) previewFormDefaults() {
	m.form.defaults = m.previewDefaults(m.form.toolNames)
}
