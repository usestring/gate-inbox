// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/opencode"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// forkOpencodeConversation copies a source conversation into a new one
// through opencode's own API and returns the copy's id. A variable so tests
// substitute a fixture instead of a live opencode.
var forkOpencodeConversation = opencode.Fork

type forkState struct {
	source store.Session
	name   textinput.Model
	// skip and childrenSkip open on the source's settings, as the migrate
	// card's do. focus is the card row ↑↓ is on: the name, then these two.
	skip         bool
	childrenSkip bool
	focus        int
}

const (
	forkFocusName = iota
	forkFocusSkip
	forkFocusChildrenSkip
	forkFocusCount
)

func (m *Model) openFork() {
	entry, ok := m.selectedRow()
	if !ok {
		return
	}
	if entry.isGroup {
		m.errBar.text = "select a session to fork"
		return
	}
	tool, ok := m.cfg.Tools[entry.sess.Tool]
	if !ok {
		m.errBar.text = fmt.Sprintf("tool %s is no longer configured", entry.sess.Tool)
		return
	}
	if err := validateForkSource(entry.sess.Tool, tool, entry.sess); err != nil {
		m.errBar.text = err.Error()
		return
	}
	name := textField("fork name", 60)
	name.SetValue(entry.sess.Name + "-fork")
	name.CursorEnd()
	name.Focus()
	m.fork = forkState{source: entry.sess, name: name,
		skip: entry.sess.SkipPermissions, childrenSkip: entry.sess.ChildrenSkipPermissions}
	m.errBar.text = ""
	m.mode = modeFork
}

func (m *Model) handleForkKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeList
		m.errBar.text = ""
		return m, nil
	case "enter":
		return m.submitFork()
	case "up":
		m.moveForkFocus(-1)
		return m, nil
	case "down":
		m.moveForkFocus(1)
		return m, nil
	case "space", "left", "right":
		switch m.fork.focus {
		case forkFocusSkip:
			m.fork.skip = !m.fork.skip
			return m, nil
		case forkFocusChildrenSkip:
			m.fork.childrenSkip = !m.fork.childrenSkip
			return m, nil
		}
	}
	if m.fork.focus != forkFocusName {
		return m, nil
	}
	var cmd tea.Cmd
	m.fork.name, cmd = m.fork.name.Update(msg)
	return m, cmd
}

func (m *Model) moveForkFocus(delta int) {
	m.fork.focus = (m.fork.focus + delta + forkFocusCount) % forkFocusCount
	if m.fork.focus == forkFocusName {
		m.fork.name.Focus()
	} else {
		m.fork.name.Blur()
	}
}

func (m *Model) submitFork() (tea.Model, tea.Cmd) {
	name := strings.ReplaceAll(strings.TrimSpace(m.fork.name.Value()), "/", "-")
	if name == "" {
		m.errBar.text = "name cannot be empty"
		return m, nil
	}
	source, err := m.store.Get(m.fork.source.ID)
	if err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	tool, ok := m.cfg.Tools[source.Tool]
	if !ok {
		m.errBar.text = fmt.Sprintf("tool %s is no longer configured", source.Tool)
		return m, nil
	}
	if err := validateForkSource(source.Tool, tool, source); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	if !isDir(source.Cwd) {
		m.errBar.text = "working directory no longer exists: " + source.Cwd
		return m, nil
	}
	if m.fork.skip && !launch.SkipsPermissions(source.Tool, tool) {
		m.errBar.text = source.Tool + " has no skip-permissions flag: turn skip permissions off"
		return m, nil
	}

	managerID := newID()
	// Before the conversation is copied or an account is chosen, so a
	// refusal leaves nothing behind.
	target, err := forkTarget(m.cfg, source, tool, managerID)
	if err == nil {
		// A model the CLI cannot be told is refused here too, not after
		// the conversation is copied.
		_, err = launch.WithModel(source.Tool, tool, "", target.model)
	}
	if err != nil {
		m.reportLaunchError(err)
		return m, nil
	}
	warning := ""
	account := ""
	if target.provider == "" {
		if account, err = accounts.Select(m.store, tool, source.Account, accounts.Request{SessionID: managerID, ToolName: source.Tool, Reason: extension.LaunchSpawn, From: source.ID, Warn: func(why string) { warning = why }}); err != nil {
			m.reportLaunchError(err)
			return m, nil
		}
	}
	agentID := ""
	if strings.Contains(tool.ForkCommand, "{new_id}") {
		agentID = uuid.NewString()
	}
	sessionFile := ""
	if strings.Contains(tool.ForkCommand, "{session_file}") {
		sessionFile, err = forkSessionFile(tool.SessionStore, source.AgentSessionID)
		if err != nil {
			m.errBar.text = err.Error()
			return m, nil
		}
	}
	baseCommand := expandForkCommand(tool.ForkCommand, source.AgentSessionID, sessionFile, agentID, name)
	if tool.SessionStore == search.ToolOpenCode {
		// opencode's TUI has no fork flag, so the manager copies the
		// conversation through opencode's API and resumes the copy.
		// The copy exists before the pane does, so the fork launches on its
		// own conversation id from the start: no capture race, and a revive
		// resumes the copy rather than the directory's most recent session.
		copied, err := forkOpencodeConversation(source.Cwd, source.AgentSessionID)
		if err != nil {
			m.errBar.text = err.Error()
			return m, nil
		}
		agentID = copied
		baseCommand = strings.ReplaceAll(tool.ResumeByIDCommand, "{id}", tmux.ShellQuote(copied))
	}
	// The fork command is the tool's own, not launch.Assemble's, so the
	// model is put on it here, as a revive puts it on the resume command.
	if baseCommand, err = launch.WithModel(source.Tool, tool, baseCommand, target.model); err != nil {
		m.reportLaunchError(err)
		return m, nil
	}
	return m.launchFork(source, tool, managerID, account, name, agentID, baseCommand, warning, target)
}

// forkLaunch is where a fork runs: its provider ("" for the account path)
// and model, the provider the build's chooser fell back from, and the line
// ForLaunch said when the provider stepped aside.
type forkLaunch struct {
	provider, model, fallbackFrom, note string
}

// forkTarget is where a fork of source runs. A source on a provider forks
// onto it, as a migration to the same CLI does (providers.Carried), so a
// fork of a proxy session is not started on a login it never had; when the
// provider no longer keeps it or the CLI cannot run on it, the fork takes
// the default a new launch would. A source on the account path stays there:
// Carried would put it on the default provider, which the source never ran
// on. Either way the fork keeps the source's model, unless it leaves the
// provider and the model is one only the provider serves.
func forkTarget(cfg config.Config, source store.Session, tool config.Tool, id string) (forkLaunch, error) {
	if source.Provider == "" {
		return forkLaunch{model: source.Model}, nil
	}
	var target forkLaunch
	var err error
	target.provider, target.model, target.fallbackFrom, err = providers.Carried(cfg, source.Provider, source.Tool, tool, source.Model,
		extension.ProviderRequest{SessionID: id, ToolName: source.Tool, Reason: extension.LaunchSpawn}, func(why string) { target.note = why })
	if err == nil && target.provider == "" {
		// Off the source's provider, with a model the login serves, as a
		// relaunch of the source would come back (accounts.OffProvider).
		target.model = providers.OffModel(cfg, source.Tool, tool, source.Provider, target.model)
	}
	return target, err
}

func (m *Model) launchFork(source store.Session, tool config.Tool, managerID, account, name, agentID, baseCommand, warning string, target forkLaunch) (tea.Model, tea.Cmd) {
	forked := store.Session{
		ID:             managerID,
		Name:           name,
		Tool:           source.Tool,
		Cwd:            source.Cwd,
		Group:          source.Group,
		Status:         status.Starting,
		AgentSessionID: agentID,
		Account:        account,
		Provider:       target.provider,
		Model:          target.model,
		FallbackFrom:   target.fallbackFrom,
		// A fork carries the conversation on, at the level picked for it.
		Effort: source.Effort,
		// And under the workload the source was tracked under.
		TrackUsageAs: source.TrackUsageAs,
		// The card's toggles, which open on the source's settings.
		SkipPermissions:         m.fork.skip,
		ChildrenSkipPermissions: m.fork.childrenSkip,
	}
	launch := func() error { return m.launchNewSession(forked, tool, baseCommand) }
	if err := launch(); err != nil {
		m.reportLaunchError(err, launch)
		return m, nil
	}
	// The resumed CLI may ask which of the source conversation to bring over
	// before it draws anything. Armed here so the poller answers it with the
	// whole conversation, which is the only answer a fork has any use for.
	m.poller.expectForkDialog(managerID, tool.ForkDialogOption, tool.ForkDialogKeys)
	// Forks start as starting, which attention excludes; clear so the row
	// the fork just created is on screen.
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	// Set before focusing, not instead of it: this is where a focus that
	// refuses -- a row filtered off the tree, a pane already gone -- leaves
	// the operator, and it must not be the form.
	m.mode = modeList
	m.errBar.text = ""
	switch {
	case warning != "":
		m.errBar.text = ownLoginFallback(warning)
	case target.note != "":
		m.errBar.text = target.note
	}
	return m.landInNewSession(managerID)
}

func validateForkSource(toolName string, tool config.Tool, source store.Session) error {
	// A shell has no fork_command either, but saying so names a config
	// field for a row that was never going to have a conversation.
	if tool.Shell {
		return fmt.Errorf("%s is a shell, not an agent - there is no conversation to fork", source.Name)
	}
	if tool.SessionStore == search.ToolOpenCode {
		if source.AgentSessionID == "" {
			return fmt.Errorf("%s has no captured conversation id", source.Name)
		}
		if !strings.Contains(tool.ResumeByIDCommand, "{id}") {
			return fmt.Errorf("tool %s resume_by_id_command must reference the conversation via {id}: opencode forks by copying the conversation and resuming the copy", toolName)
		}
		return nil
	}
	if tool.ForkCommand == "" {
		return fmt.Errorf("tool %s has no fork_command", toolName)
	}
	if !strings.Contains(tool.ForkCommand, "{id}") && !strings.Contains(tool.ForkCommand, "{session_file}") {
		return fmt.Errorf("tool %s fork_command must reference the source via {id} or {session_file}", toolName)
	}
	if source.AgentSessionID == "" {
		return fmt.Errorf("%s has no captured conversation id", source.Name)
	}
	return nil
}

// forkSessionFile locates a source conversation's file for {session_file}.
// A variable so tests stand in for a driver.
var forkSessionFile = agentsession.SessionFile

func expandForkCommand(template, sourceID, sessionFile, newID, name string) string {
	return strings.NewReplacer(
		"{id}", tmux.ShellQuote(sourceID),
		"{session_file}", tmux.ShellQuote(sessionFile),
		"{new_id}", tmux.ShellQuote(newID),
		"{name}", tmux.ShellQuote(name),
	).Replace(template)
}

func (m *Model) viewFork() string {
	body := "  source  " + valueStyle.Render(m.fork.source.Name) + "\n" +
		"  group   " + groupBadge(displayGroup(m.fork.source.Group)) + "\n" +
		formField("name", m.fork.name.View(), m.fork.focus == forkFocusName) +
		formField("perms", m.viewSkipToggleFor(m.fork.skip, launch.SkipsPermissions(m.fork.source.Tool, m.cfg.Tools[m.fork.source.Tool]), m.fork.source.Tool), m.fork.focus == forkFocusSkip) +
		formField("children", m.viewSkipToggle(m.fork.childrenSkip, true), m.fork.focus == forkFocusChildrenSkip)
	return m.card("↳ Fork Session", body, [][2]string{{"↵", "create"}, {"↑↓", "move"}, {"←→", "change"}, {"esc", "cancel"}})
}
