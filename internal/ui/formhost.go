// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// formHostOptionsMsg is a worker's answer to the card's launch-options
// request: the directory it permits and the CLIs it has installed. pick is
// the CLI the operator had selected when the request went out, so the
// worker's list can land on the same name when it has it.
type formHostOptionsMsg struct {
	host    string
	pick    string
	options sessioncmd.HostLaunchOptions
	err     error
}

// formRemoteLaunchedMsg is a worker's answer to a launch the card asked for.
type formRemoteLaunchedMsg struct {
	host    string
	session sessioncmd.HostSession
	err     error
}

// startSessionOnHost is the new-session key. The destination is a row on the
// card, so a board with a worker to launch on opens that card; one with no
// worker keeps the shortcuts it has always had, instant spawn and agent picker
// included.
//
// The always-ask key is the exception: it asks which agent, and that is the
// whole of its card. A board with a worker still opens it, since a key whose
// one question is the box has nowhere to put a destination row, and its more
// options key leads to the form for the launch that wants one.
func (m *Model) startSessionOnHost(action keymap.Action) (tea.Model, tea.Cmd) {
	if action == keymap.NewSessionPick {
		if m.mode == modeCleared {
			m.dismissCleared()
		}
		return m.startNewSessionPick()
	}
	if len(m.launchHostNames()) == 0 {
		return m.startLocalSession(action)
	}
	if m.mode == modeCleared {
		m.dismissCleared()
	}
	return m, m.openForm()
}

// startLocalSession is the new-session key on a board that launches nothing
// but here.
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

// launchHostNames is every configured worker that granted this board remote
// launch, in name order.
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

// formShowsHost reports whether the card offers a destination row: only when a
// worker granted remote launch, so a board without one keeps the card it had.
func (m *Model) formShowsHost() bool { return len(m.form.hosts) > 0 }

// formLocal reports whether the card's session would run here rather than on a
// worker. The rows a worker decides for itself -- provider, effort,
// permissions, group and directory -- are drawn only while it does.
func (m *Model) formLocal() bool { return m.form.host == "" }

// formFieldShown reports whether field is drawn, and so focusable, on the card
// as it stands. The four rows every destination answers -- CLI, model, name and
// prompt -- are always on it.
func (m *Model) formFieldShown(field int) bool {
	switch field {
	case fieldHost:
		return m.formShowsHost()
	case fieldProvider:
		return m.formLocal() && m.formShowsProvider()
	case fieldEffort:
		return m.formLocal() && m.formShowsEffort()
	case fieldSkip, fieldChildrenSkip, fieldGroup, fieldDir:
		return m.formLocal()
	}
	return true
}

// formHostLabel is what the destination row shows for host.
func formHostLabel(host string) string {
	if host == "" {
		return "This machine"
	}
	return host
}

// cycleHost steps the destination row, wrapping at the ends. A worker's launch
// options are asked for on the way in, so the tool row can show what it has
// installed rather than this machine's list.
func (m *Model) cycleHost(delta int) tea.Cmd {
	if m.form.hostLaunching {
		return nil
	}
	choices := append([]string{""}, m.form.hosts...)
	at := slices.Index(choices, m.form.host)
	return m.setHost(choices[(at+delta+len(choices))%len(choices)])
}

// setHost points the card at a destination. This machine's CLI list and
// selection are kept for the way back; a worker replaces them with its own once
// it answers.
func (m *Model) setHost(host string) tea.Cmd {
	f := &m.form
	if f.host == host {
		return nil
	}
	if f.host == "" {
		f.localTools, f.localToolIndex = f.toolNames, f.toolIndex
	}
	f.host, f.hostOptions, f.hostErr = host, nil, ""
	if host == "" {
		f.hostLoading = false
		f.toolNames, f.toolIndex = f.localTools, f.localToolIndex
		// The model row takes this machine's default back, since a worker's
		// launch cleared it.
		m.applyFormDefaults()
		return nil
	}
	// The CLI the operator had picked rides the request, so the worker's own
	// list can land on the same name rather than on its first entry.
	pick := m.selectedToolName()
	f.hostLoading = true
	f.toolNames, f.toolIndex = nil, 0
	configDir, hostCfg := m.hooks.ConfigDir(), m.cfg.Hosts[host]
	return func() tea.Msg {
		options, err := remotehost.LaunchOptions(configDir, hostCfg)
		return formHostOptionsMsg{host: host, pick: pick, options: options, err: err}
	}
}

// applyFormHostOptions lands a worker's options on the card: its installed CLIs
// become the tool row's list, keeping the CLI the operator had picked when that
// one is among them. A reply for a destination they have already left is
// dropped, so a slow worker cannot overwrite the card with its own answer.
func (m *Model) applyFormHostOptions(msg formHostOptionsMsg) {
	f := &m.form
	if msg.host != f.host {
		return
	}
	f.hostLoading = false
	if msg.err != nil {
		f.hostErr = cleanText(msg.err.Error())
		return
	}
	if len(msg.options.Tools) == 0 {
		f.hostErr = "no agent CLI is installed on " + msg.host
		return
	}
	options := msg.options
	f.hostOptions = &options
	f.toolNames = options.Tools
	f.toolIndex = max(0, slices.Index(options.Tools, msg.pick))
	// A model this card filled in belongs to this machine's CLI, not to the
	// one the worker will run; a name the operator typed stays.
	if !f.modelSet {
		f.model.SetValue("")
		f.model.CursorEnd()
	}
}

// viewHostField draws the destination row, with the directory a worker will
// open the session in under it -- or why it could not say.
func (m *Model) viewHostField() string {
	f := &m.form
	label := subtleStyle.Render("\u25c2 ") + valueStyle.Render(formHostLabel(f.host)) + subtleStyle.Render(" \u25b8")
	if f.host == "" {
		return label
	}
	switch {
	case f.hostErr != "":
		return label + "\n" + mutedStyle.Render(textfmt.TruncateWidth(f.hostErr, m.formValueWidth(), "\u2026"))
	case f.hostLoading:
		return label + "\n" + subtleStyle.Render("checking launch permission\u2026")
	case f.hostOptions != nil:
		return label + "\n" + subtleStyle.Render(textfmt.TruncateWidth(cleanText(f.hostOptions.Directory), m.formValueWidth(), "\u2026"))
	}
	return label
}

// submitFormOnHost asks the selected worker to create the session. The worker
// owns the directory, the routing, the permissions and the group, so the card
// sends only what its remaining rows answer: CLI, model, name and prompt.
func (m *Model) submitFormOnHost() tea.Cmd {
	f := &m.form
	switch {
	case f.hostLaunching:
		return nil
	case f.hostLoading:
		m.errBar.text = "still asking " + f.host + " what it can launch"
		return nil
	case f.hostErr != "":
		m.errBar.text = f.hostErr
		return nil
	case f.hostOptions == nil:
		m.errBar.text = "no answer from " + f.host + " yet"
		return nil
	}
	toolName := m.selectedToolName()
	if !slices.Contains(f.hostOptions.Tools, toolName) {
		m.errBar.text = toolName + " is not installed on " + f.host
		return nil
	}
	if f.prompt.pasting() {
		m.errBar.text = "still reading the pasted image - try again in a moment"
		return nil
	}
	// A pasted image is a temp file on this machine; the worker would get a
	// path it cannot open.
	if len(f.prompt.attachments) > 0 {
		m.errBar.text = "a worker cannot read an image pasted here: remove it or launch on this machine"
		return nil
	}
	prompt := f.prompt.message()
	if strings.HasPrefix(prompt, "-") {
		m.errBar.text = `prompt cannot start with "-": the tool would read it as a flag`
		return nil
	}
	m.errBar.text = ""
	f.hostLaunching = true
	configDir, hostCfg, name := m.hooks.ConfigDir(), m.cfg.Hosts[f.host], f.host
	request := sessioncmd.HostLaunchRequest{
		Tool:   toolName,
		Model:  m.formModel(),
		Name:   strings.TrimSpace(f.name.Value()),
		Prompt: prompt,
	}
	return func() tea.Msg {
		session, err := remotehost.Launch(configDir, hostCfg, request)
		return formRemoteLaunchedMsg{host: name, session: session, err: err}
	}
}

// finishFormRemoteLaunch lands a launch a worker accepted: the browser opens on
// the new session, which is the only place it can be watched from here. A
// refusal leaves the card up, with the worker's words in the bar.
func (m *Model) finishFormRemoteLaunch(msg formRemoteLaunchedMsg) tea.Cmd {
	m.form.hostLaunching = false
	if msg.err != nil {
		m.errBar.text = cleanText(msg.err.Error())
		return nil
	}
	m.form.prompt.release()
	m.form = form{}
	// The selection is made after the browser opens, which is where a launch
	// that skipped preselecting a waiting row says so.
	refresh := m.openRemoteSessions()
	m.remote.selected = remoteSessionKey{host: msg.host, id: msg.session.ID}
	return refresh
}
