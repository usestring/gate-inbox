package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/tracing"
)

func (m mode) String() string {
	switch m {
	case modeList:
		return "list"
	case modeForm:
		return "form"
	case modeConfirmDelete:
		return "confirm-delete"
	case modeHelp:
		return "help"
	case modeRename:
		return "rename"
	case modeFork:
		return "fork"
	case modeMove:
		return "move"
	case modeGroupForm:
		return "group-form"
	case modeSettings:
		return "settings"
	case modeLaunchHint:
		return "launch-hint"
	case modeFocus:
		return "focus"
	case modeNameSweep:
		return "name-sweep"
	case modeWelcome:
		return "welcome"
	case modeTmuxHint:
		return "tmux-hint"
	case modeAgentPick:
		return "agent-pick"
	case modeExtensionView:
		return "extension-view"
	case modeQuickActions:
		return "quick-actions"
	case modeRemoteSessions:
		return "remote-sessions"
	case modePanePicker:
		return "pane-picker"
	case modeRefPicker:
		return "ref-picker"
	case modeRestartWith:
		return "restart-with"
	case modeApprovals:
		return "approvals"
	case modeHeadPane:
		return "head-pane"
	case modeCleared:
		return "cleared"
	case modePlacing:
		return "placing"
	}
	return fmt.Sprintf("mode(%d)", int(m))
}

// Update is the logging seam around the model's own update. What a key press
// dispatched to does not survive the call, and none of it may be read from a
// returned command: that is a data race, and a log line is not worth one. The
// snapshot is taken here instead, on the Bubble Tea event loop.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch req := msg.(type) {
	case DumpRequest:
		select {
		case req.Reply <- m.dumpState():
		default:
		}
		m.frameUnchanged()
		return m, nil
	case LoopPing:
		select {
		case req.Reply <- struct{}{}:
		default:
		}
		m.frameUnchanged()
		return m, nil
	}
	before := m.mode
	key, isKey := msg.(tea.KeyPressMsg)
	meta, journaled := m.inputBefore(msg)
	// Read for every message: the slow-loop guard needs it (slowloop.go), and
	// the journal and the trace share it.
	started := loopNow()
	logged := logging.Enabled(logging.LevelInfo)
	// The per-key record is debug. At info it was every keystroke on the
	// board -- 3,554 lines in 3.5 hours, with the row's session and name --
	// when what an operator reads the log for is the mode a key changed,
	// which info still records below.
	keyLogged := isKey && logging.Enabled(logging.LevelDebug)
	traced := tracing.Enabled()
	if traced {
		// Armed for the length of the handler, so a blocking call inside it
		// knows to hand its span to the dispatch rather than emit one of its
		// own. traceDispatch disarms it.
		m.dispatching = true
	}
	var snap dispatchSnapshot
	if keyLogged {
		snap = m.snapshotDispatch(key)
	}
	m.reportInput(msg)
	if isKey {
		m.reportKey(key)
	}
	reused := m.frameReuse
	model, cmd := m.update(msg)
	// A handler that left the whole frame alone left the rail alone too. A
	// flag already set before it ran says nothing about this handler.
	vouched := m.railKept || m.frameReuse && !reused
	if m.quick.active && !m.canDockSnippetMenu() {
		m.closeQuickMode()
		vouched = false
	}
	m.settleRail(vouched)
	m.reportView()
	// The new-session box opens from many paths; whichever opened it, the
	// chooser is asked once about the CLIs it lists.
	if m.mode == modeAgentPick && before != modeAgentPick {
		cmd = tea.Batch(cmd, m.agentPickQuotaCmd(), m.pickAccountsCmd())
	}
	m.trackReviewVisit(msg, time.Now())
	took := loopNow().Sub(started)
	if traced {
		m.traceDispatch(model, msg, key, isKey, started)
	}
	// The mode is read off what update returned rather than off m, so a
	// handler that ever answers with a different model is still reported as
	// the one that took effect.
	after := m.mode
	if updated, ok := model.(*Model); ok {
		after = updated.mode
	}
	if took >= loopSlow {
		m.noteSlowUpdate(msg, key, isKey, meta.branch, before, after, took)
	}
	if journaled {
		// Journaled whatever the log level: the journal is what a dump of a
		// board that "stopped taking keys" is read for. See inputjournal.go.
		m.journalInput(meta, msg, before, after, started)
	}
	if !logged {
		return model, cmd
	}
	if keyLogged {
		snap.log(after)
		return model, cmd
	}
	if after != before {
		reason := fmt.Sprintf("%T", msg)
		if isKey {
			reason = "key " + key.String()
		}
		logging.Info("mode changed", "from", before.String(), "to", after.String(), "reason", reason)
	}
	return model, cmd
}

// dispatchSnapshot is what the handler is about to consume, read before it
// runs and therefore before it can change any of it.
type dispatchSnapshot struct {
	key       string
	mode      mode
	branch    string
	searching bool
	quick     bool
	triage    bool
	focusable bool
	cursor    int
	rows      int
	row       string
	session   string
	name      string
	tool      string
	status    string
	archived  bool
	search    string
}

func (m *Model) snapshotDispatch(key tea.KeyPressMsg) dispatchSnapshot {
	snap := dispatchSnapshot{
		key:       key.String(),
		mode:      m.mode,
		branch:    m.dispatchBranch(),
		searching: m.searching,
		quick:     m.quick.active,
		triage:    m.triage,
		focusable: m.enterFocuses(),
		cursor:    m.cursor,
		rows:      len(m.rows),
		row:       "none",
		search:    m.search,
	}
	entry, ok := m.cursorRow()
	if !ok {
		return snap
	}
	switch {
	case entry.isGroup:
		snap.row, snap.name = "group", entry.group
	case entry.isArtifact():
		snap.row, snap.name = "artifact", entry.art.label
	case entry.isHead():
		snap.row, snap.name = "header", entry.sess.Name
	default:
		snap.row, snap.name = "session", entry.sess.Name
	}
	snap.session = entry.sess.ID
	snap.tool = entry.sess.Tool
	snap.status = entry.sess.Status
	snap.archived = entry.sess.Archived
	return snap
}

// dispatchBranch names the handler handleKey is about to pick, in the order
// it picks them, so a key that "did nothing" can be traced to the branch that
// swallowed it rather than guessed at.
func (m *Model) dispatchBranch() string {
	if m.split.resizeMode {
		return "resize"
	}
	if m.mode != modeList {
		return m.mode.String()
	}
	if m.searching {
		return "search"
	}
	if m.quick.active {
		return "quick"
	}
	if entry, ok := m.cursorRow(); ok && entry.isArtifact() {
		return "artifact"
	}
	return "list"
}

func (s dispatchSnapshot) log(after mode) {
	fields := []any{
		"key", s.key,
		"branch", s.branch,
		"mode", s.mode.String(),
		"row", s.row,
		"name", s.name,
		"cursor", fmt.Sprintf("%d/%d", s.cursor, s.rows),
		"searching", s.searching,
		"quick", s.quick,
		"triage", s.triage,
		"enterFocuses", s.focusable,
	}
	if s.session != "" {
		fields = append(fields, "session", s.session, "tool", s.tool, "status", s.status, "archived", s.archived)
	}
	if strings.TrimSpace(s.search) != "" {
		fields = append(fields, "query", s.search)
	}
	if after != s.mode {
		fields = append(fields, "became", after.String())
	}
	logging.Debug("key", fields...)
}
