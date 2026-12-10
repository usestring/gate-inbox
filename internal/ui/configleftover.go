package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

// A config.toml beside a store that holds the board's settings is not read.
// The one the import read stays, unchanged, for older builds still running,
// and is not mentioned. One changed since -- edited from older docs, written
// by an older build, or restored from a backup -- would otherwise be ignored
// without a word, so the board says so, on the status bar when it appears
// and in the key map while it stays, and `gate-inbox config import` is how it
// is taken. A file that sets nothing but defaults is left unmentioned: it is
// the template an older build writes when it finds config.toml missing, and
// taking it would only undo the operator's settings.

// configLeftoverEvery is how often the board looks for one. It is a stat
// and one indexed row, plus reading the file while there is one, and a file
// someone just wrote can wait a minute.
const configLeftoverEvery = time.Minute

type configLeftoverMsg struct{ path string }

type configLeftoverTickMsg struct{}

func (m *Model) checkLeftoverConfig() tea.Msg {
	if m.store == nil {
		return configLeftoverMsg{}
	}
	path, _ := m.store.LeftoverConfigIn()
	return configLeftoverMsg{path: path}
}

func configLeftoverTick() tea.Cmd {
	return tea.Tick(configLeftoverEvery, func(time.Time) tea.Msg { return configLeftoverTickMsg{} })
}

// noteLeftoverConfig records what the last look found, and puts a newly
// found file on the status bar.
func (m *Model) noteLeftoverConfig(path string) {
	if path != "" && path != m.configLeftover {
		m.errBar.text = configLeftoverText(path)
	}
	m.configLeftover = path
}

func configLeftoverText(path string) string {
	return path + " has changed since the import and is not read: the board's settings are in its store. `gate-inbox config status` says more"
}

// configLeftoverHelpSection is the key map's note while the file is there.
func (m *Model) configLeftoverHelpSection() (helpSection, bool) {
	if m.configLeftover == "" {
		return helpSection{}, false
	}
	return helpSection{title: "config", rows: []helpRow{
		lit("!", configLeftoverText(m.configLeftover)),
		note("`gate-inbox config import --merge <file>` lays it over your settings, `gate-inbox config import <file>` makes it them; otherwise move it away."),
	}}, true
}
