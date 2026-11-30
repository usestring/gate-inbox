package ui

import (
	"strings"

	"github.com/usestring/gate-inbox/internal/providers"
)

// previewFormDefaults records, for each of the card's CLIs whose tool block
// names no provider, the one the build's chooser previews as its default
// (providers.PreviewDefault), so the model row can offer that provider's
// models while the provider row stays on the default. Only a preview: the
// launch still asks the chooser, whose answer and fallback stand, and the
// preview does no I/O, so the card can open on it at once.
func (m *Model) previewFormDefaults() {
	m.form.defaults = nil
	if len(m.cfg.Providers) == 0 {
		return
	}
	for _, name := range m.form.toolNames {
		tool, ok := m.cfg.Tools[name]
		if !ok || m.isShell(name) || strings.TrimSpace(tool.Provider) != "" {
			continue
		}
		if preview := providers.PreviewDefault(name); preview != "" {
			if m.form.defaults == nil {
				m.form.defaults = map[string]string{}
			}
			m.form.defaults[name] = preview
		}
	}
}
