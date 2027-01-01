package ui

import (
	"path/filepath"
	"strconv"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// spawnInstant starts an agent once the picker has named the CLI.
//
// Nothing else is asked. The group is the one under the cursor, the directory
// is what that group resolves to, and the name is derived from that directory
// until the agent's own conversation title replaces it. The form is still
// there, on its own key, for a spawn somebody wants to decide the rest of.
//
// The CLI is the one question, because it is the only answer that changes what
// gets launched and the only one an operator regularly wants different from
// last time; see agentpick.go for why it is asked in a box rather than taken
// from a setting.
//
// No first prompt means no rename directive either: the directive is a turn
// the agent has to spend before it can do anything, and an agent nobody has
// spoken to yet has nothing to name itself after. The title pass names the row
// once there is a conversation to read, which costs the agent nothing.
func (m *Model) spawnInstant(toolName string) (tea.Model, tea.Cmd) {
	return m.spawnInstantIn(toolName, m.contextGroup())
}

func (m *Model) spawnInstantIn(toolName, group string) (tea.Model, tea.Cmd) {
	return m.spawnInstantWith(toolName, group, "", "", "")
}

func (m *Model) spawnInstantInPrompt(toolName, group, prompt string) (tea.Model, tea.Cmd) {
	return m.spawnInstantWithPromptGen(toolName, group, "", "", "", prompt, 0, "")
}

func (m *Model) spawnInstantInPromptGen(toolName, group, prompt string, gen uint64) (tea.Model, tea.Cmd) {
	return m.spawnInstantWithPromptGen(toolName, group, "", "", "", prompt, gen, "")
}

// spawnInstantWith is spawnInstantIn on a model, provider and account the
// new-session box chose: provider a name, providers.None, or "" for the CLI's
// default, model "" for the default's, and account "" for the operator's
// account routing.
func (m *Model) spawnInstantWith(toolName, group, model, provider, account string) (tea.Model, tea.Cmd) {
	return m.spawnInstantWithPrompt(toolName, group, model, provider, account, "")
}

// spawnInstantWithPrompt is spawnInstantWith carrying a first prompt: the
// holding box's text, typed while placement was being asked (see
// placing.go). It rides the launch the way the form's prompt does, so the
// agent meets it as its first message rather than as a later send.
//
// The launch itself runs in a background command (see instantasync.go):
// choosing the provider, composing the launch and creating the pane
// used to freeze the board's event loop for the duration. The holding
// box stays up while it runs, so typing never lands on the list; its
// generation, gen, links the landing back to the box. Zero opens a
// holding box for the spawn, so every instant launch is typeable from
// the moment it is chosen. doneNote is a status line the landing
// reports on success (auto's account of its start).
func (m *Model) spawnInstantWithPrompt(toolName, group, model, provider, account, prompt string) (tea.Model, tea.Cmd) {
	return m.spawnInstantWithPromptGen(toolName, group, model, provider, account, prompt, 0, "")
}

func (m *Model) spawnInstantWithPromptGen(toolName, group, model, provider, account, prompt string, gen uint64, doneNote string) (tea.Model, tea.Cmd) {
	if toolName == "" {
		m.errBar.text = m.noCLIText()
		return m, nil
	}
	dir, ok := resolveExistingDir("", m.groupDefaultDir(group))
	if !ok {
		m.errBar.text = "working directory does not exist: " + dir
		return m, nil
	}
	name := m.derivedSessionName(dir, toolName)
	tool := m.cfg.Tools[toolName]
	tool = launch.WithLaunchOverlap(tool, storedExperiment(m.store, store.LaunchOverlapSetting))
	gen = m.beginPlacingStart(gen, toolName)
	id := newID()
	var ready *readyagent.Record
	if rec, ok := m.claimReadyAgent(tool); ok {
		// Claimed here, on the loop, so the row is templated under the id the
		// agent started with; the launch takes its pane or ends it.
		id, ready = rec.ID, &rec
	}
	run := instantSpawnRun{
		cfg:      m.cfg,
		st:       m.store,
		driver:   m.tmux,
		hooks:    m.hooks,
		tool:     tool,
		toolName: toolName,
		dir:      dir,
		group:    group,
		model:    model,
		provider: provider,
		account:  account,
		prompt:   prompt,
		width:    m.previewPaneWidth(),
		height:   m.previewPaneHeight(),
		gen:      gen,
		doneNote: doneNote,
		ready:    ready,
		sess: store.Session{
			ID:         id,
			Name:       name,
			Tool:       toolName,
			Cwd:        dir,
			Group:      group,
			NameSource: store.SourceDerived,
			Status:     status.Starting,
		},
	}
	return m, func() tea.Msg { return run.do() }
}

// derivedSessionName is what an instant spawn wears until its conversation has
// a title: the working directory's own name, and the counter that tells a
// burst of them apart.
//
// The shape is adoption's, deliberately -- basename, then "-2", "-3" -- because
// that is the shape the store recognises as a name the manager made up, and a
// row whose name reads as derived is a row the title pass is allowed to rename.
func (m *Model) derivedSessionName(dir, toolName string) string {
	base := filepath.Base(dir)
	switch base {
	case "", ".", string(filepath.Separator):
		base = toolName
	}
	taken := make(map[string]bool, len(m.sessions))
	for _, sess := range m.sessions {
		taken[sess.Name] = true
	}
	if !taken[base] {
		return base
	}
	for n := 2; ; n++ {
		candidate := base + "-" + strconv.Itoa(n)
		if !taken[candidate] {
			return candidate
		}
	}
}
