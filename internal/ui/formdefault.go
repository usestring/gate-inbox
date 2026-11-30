package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/providers"
)

// formDefaultMsg is the provider a CLI's default resolves to, answered by
// the build's DefaultProviderChooser off the event loop. formGen ties it to
// the card that asked: a card opened since has asked again.
type formDefaultMsg struct {
	formGen  int
	tool     string
	provider string
}

// resolveFormDefaults asks the build's chooser, in the background, which
// provider each of the card's CLIs defaults to, so the model row can offer
// that provider's models. Only a CLI whose tool block names no provider and
// that can run on one is asked; the chooser is the only place its default
// lives. Until an answer comes the row says it is resolving, and typing is
// never held up: a CLI whose answer never comes, or errs, stays free text.
func (m *Model) resolveFormDefaults() tea.Cmd {
	if len(m.cfg.Providers) == 0 {
		return nil
	}
	cfg, formGen := m.cfg, m.form.prompt.gen
	var cmds []tea.Cmd
	for _, name := range m.form.toolNames {
		tool, ok := cfg.Tools[name]
		if !ok || m.isShell(name) || strings.TrimSpace(tool.Provider) != "" {
			continue
		}
		if m.form.resolving == nil {
			m.form.resolving = map[string]bool{}
		}
		m.form.resolving[name] = true
		cmds = append(cmds, func() tea.Msg {
			// Choose bounds the chooser's call itself.
			provider, err := providers.Choose(cfg, name, tool, "", extension.ProviderRequest{Reason: extension.LaunchSpawn})
			if err != nil {
				provider = ""
			}
			return formDefaultMsg{formGen: formGen, tool: name, provider: provider}
		})
	}
	return tea.Batch(cmds...)
}

// finishFormDefault records a CLI's resolved default on the card that asked
// for it.
func (m *Model) finishFormDefault(msg formDefaultMsg) {
	if msg.formGen != m.form.prompt.gen {
		return
	}
	delete(m.form.resolving, msg.tool)
	if m.form.defaults == nil {
		m.form.defaults = map[string]string{}
	}
	m.form.defaults[msg.tool] = msg.provider
}
