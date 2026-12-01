package ui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

const (
	remoteToolField = iota
	remoteModelField
	remoteNameField
	remotePromptField
	remoteFieldCount
)

type remoteLaunchForm struct {
	hosts       []string
	index       int
	original    mode
	action      keymap.Action
	opening     bool
	launching   bool
	options     sessioncmd.HostLaunchOptions
	tool        int
	focus       int
	model, name textinput.Model
	prompt      textarea.Model
}

type remoteLaunchOptionsMsg struct {
	options sessioncmd.HostLaunchOptions
	err     error
}

type remoteLaunchedMsg struct {
	session sessioncmd.HostSession
	err     error
}

func (m *Model) startSessionOnHost(action keymap.Action) (tea.Model, tea.Cmd) {
	hosts := m.launchHostNames()
	if len(hosts) == 0 {
		return m.startLocalSession(action)
	}
	m.remoteLaunch = remoteLaunchForm{
		hosts: append([]string{""}, hosts...), action: action, original: m.mode,
	}
	m.errBar.text = ""
	m.mode = modeRemoteLaunch
	return m, nil
}

func (m *Model) launchHostNames() []string {
	var hosts []string
	for name, host := range m.cfg.Hosts {
		if host.LaunchTokenFile != "" {
			hosts = append(hosts, name)
		}
	}
	slices.Sort(hosts)
	return hosts
}

func (m *Model) startLocalSession(action keymap.Action) (tea.Model, tea.Cmd) {
	switch action {
	case keymap.NewSessionPick:
		return m.startNewSessionPick()
	case keymap.NewSessionForm:
		return m, m.openForm()
	default:
		return m.startNewSession()
	}
}

func (m *Model) handleRemoteLaunchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	f := &m.remoteLaunch
	if f.launching || f.opening {
		return m, nil
	}
	if msg.String() == "esc" {
		m.errBar.text = ""
		if f.options.Tools == nil {
			m.mode = f.original
			m.remoteLaunch = remoteLaunchForm{}
		} else {
			f.options = sessioncmd.HostLaunchOptions{}
		}
		return m, nil
	}
	if f.options.Tools == nil {
		return m, m.pickLaunchHost(msg)
	}
	switch msg.String() {
	case "tab", "shift+tab":
		delta := 1
		if msg.String() == "shift+tab" {
			delta = -1
		}
		return m, f.focusField((f.focus + delta + remoteFieldCount) % remoteFieldCount)
	case "shift+enter":
		if f.focus == remotePromptField {
			f.prompt.InsertString("\n")
		}
		return m, nil
	case "enter":
		return m, m.submitRemoteLaunch()
	case "left", "up", "right", "down":
		if f.focus == remoteToolField {
			delta := 1
			if key := msg.String(); key == "up" || key == "left" {
				delta = -1
			}
			f.tool = (f.tool + delta + len(f.options.Tools)) % len(f.options.Tools)
			return m, nil
		}
	}
	return m, f.updateInput(msg)
}

func (m *Model) pickLaunchHost(msg tea.KeyPressMsg) tea.Cmd {
	f := &m.remoteLaunch
	switch msg.String() {
	case "up", "left":
		f.index = (f.index + len(f.hosts) - 1) % len(f.hosts)
	case "down", "right", "tab":
		f.index = (f.index + 1) % len(f.hosts)
	case "enter":
		if f.index == 0 {
			m.mode = f.original
			action := f.action
			m.remoteLaunch = remoteLaunchForm{}
			if m.mode == modeCleared {
				m.dismissCleared()
			}
			_, cmd := m.startLocalSession(action)
			return cmd
		}
		host := m.cfg.Hosts[f.hosts[f.index]]
		configDir := m.hooks.ConfigDir()
		f.opening = true
		m.errBar.text = ""
		return func() tea.Msg {
			options, err := remotehost.LaunchOptions(configDir, host)
			return remoteLaunchOptionsMsg{options: options, err: err}
		}
	}
	return nil
}

func (m *Model) applyRemoteLaunchOptions(msg remoteLaunchOptionsMsg) {
	f := &m.remoteLaunch
	f.opening = false
	if msg.err != nil {
		m.errBar.text = cleanText(msg.err.Error())
		return
	}
	if len(msg.options.Tools) == 0 {
		m.errBar.text = "No agent CLI is installed on this host"
		return
	}
	f.options = msg.options
	f.tool, f.focus = 0, remoteToolField
	f.model = textField("default", 60)
	f.name = textField("optional", 60)
	f.prompt = promptField().input
	f.prompt.SetHeight(3)
}

func (f *remoteLaunchForm) focusField(field int) tea.Cmd {
	f.model.Blur()
	f.name.Blur()
	f.prompt.Blur()
	f.focus = field
	switch field {
	case remoteModelField:
		return f.model.Focus()
	case remoteNameField:
		return f.name.Focus()
	case remotePromptField:
		return f.prompt.Focus()
	}
	return nil
}

func (f *remoteLaunchForm) updateInput(msg tea.Msg) tea.Cmd {
	if f.launching {
		return nil
	}
	var cmd tea.Cmd
	switch f.focus {
	case remoteModelField:
		f.model, cmd = f.model.Update(msg)
	case remoteNameField:
		f.name, cmd = f.name.Update(msg)
	case remotePromptField:
		f.prompt, cmd = f.prompt.Update(msg)
	}
	return cmd
}

func (m *Model) submitRemoteLaunch() tea.Cmd {
	f := &m.remoteLaunch
	f.launching = true
	m.errBar.text = ""
	host := m.cfg.Hosts[f.hosts[f.index]]
	configDir := m.hooks.ConfigDir()
	request := sessioncmd.HostLaunchRequest{
		Tool: f.options.Tools[f.tool], Name: f.name.Value(),
		Model: f.model.Value(), Prompt: f.prompt.Value(),
	}
	return func() tea.Msg {
		session, err := remotehost.Launch(configDir, host, request)
		return remoteLaunchedMsg{session: session, err: err}
	}
}

func (m *Model) finishRemoteLaunch(msg remoteLaunchedMsg) tea.Cmd {
	f := &m.remoteLaunch
	f.launching = false
	if msg.err != nil {
		m.errBar.text = cleanText(msg.err.Error())
		return nil
	}
	selected := remoteSessionKey{host: f.hosts[f.index], id: msg.session.ID}
	var leave tea.Cmd
	switch f.original {
	case modeFocus:
		leave = m.leaveFocus()
	case modeCleared:
		m.dismissCleared()
	}
	m.remoteLaunch = remoteLaunchForm{}
	refresh := m.openRemoteSessions()
	m.remote.selected, m.remote.preselect = selected, false
	return tea.Batch(leave, refresh)
}

func (m *Model) viewRemoteLaunch() string {
	f := &m.remoteLaunch
	width := max(24, min(76, m.width-4))
	inner := cardInnerWidth(width)
	if f.options.Tools == nil {
		var lines []string
		visible := max(1, min(12, m.height-10))
		start := max(0, f.index-visible+1)
		for i := start; i < min(len(f.hosts), start+visible); i++ {
			label := f.hosts[i]
			if i == 0 {
				label = "This machine"
			}
			lines = append(lines, launchChoice(i == f.index, textfmt.TruncateWidth(label, inner-2, "…")))
		}
		if f.opening {
			lines = append(lines, "", mutedStyle.Render("Checking launch permission…"))
		}
		return m.cardSized(width, "Launch on", strings.Join(lines, "\n"),
			[][2]string{{"↑↓", "pick"}, {"↵", "continue"}, {"esc", "back"}})
	}

	// Give widgets the current width without moving the cursor in their value.
	model, name, prompt := f.model, f.name, f.prompt
	model.SetWidth(max(1, inner-12))
	name.SetWidth(max(1, inner-12))
	prompt.SetWidth(max(1, inner-2))
	tool := textfmt.TruncateWidth(cleanText(f.options.Tools[f.tool]), max(1, inner-13), "…")
	if len(f.options.Tools) > 1 {
		tool = "← " + tool + " →"
	}
	lines := []string{
		mutedStyle.Render(textfmt.TruncateWidth(cleanText(f.options.Directory), inner, "…")),
		"",
		launchChoice(f.focus == remoteToolField, "Agent   "+tool),
		launchChoice(f.focus == remoteModelField, "Model   "+model.View()),
		launchChoice(f.focus == remoteNameField, "Name    "+name.View()),
		launchChoice(f.focus == remotePromptField, "Prompt"),
		prompt.View(),
	}
	if f.launching {
		lines = append(lines, mutedStyle.Render("Starting session…"))
	}
	return m.cardSized(width, "New session on "+f.hosts[f.index], strings.Join(lines, "\n"),
		[][2]string{{"tab", "field"}, {"←→", "agent"}, {"↵", "launch"}, {"esc", "back"}})
}

func launchChoice(selected bool, text string) string {
	if selected {
		return keyStyle.Render("❯ ") + text
	}
	return "  " + text
}
