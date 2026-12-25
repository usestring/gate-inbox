package ui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A hosted row is a session running on a linked worker -- the DevBox -- drawn
// in the same rail as the local ones. It is deliberately not a store.Session
// with a host painted on it: this board cannot send to it, archive it, mute
// it or revive it, because the worker's board owns all of that. So the row
// carries the snapshot fields the rail draws, and every action but attaching
// is refused by name rather than by luck. See hostedRowActions.
//
// The rows are not a section of their own. They sit among this board's
// ungrouped sessions in whatever order the list is in, the name drawn in
// yellow and the host named in the meta, so the queue reads as one queue and
// a row from the other machine is still plain at a glance. A host that has
// not answered yet, or never could, has no rows to draw, so it gets one
// status row of its own until it does. See buildTree.
//
// Steering a hosted session from here is the next slice; until then the
// refusal says so, and the session is reachable by attaching to it.

// hostedRefreshInterval is how often each rail host is asked for its session
// list. One SSH round trip per host per pass: the snapshot is a database
// read on the worker and nothing it returns changes faster than a person
// can act on it.
const hostedRefreshInterval = 15 * time.Second

// hostedRail is the last snapshot of every host shown in the rail, keyed by
// the name the board's config gives it.
type hostedRail struct {
	hosts map[string]hostedHostState
}

type hostedHostState struct {
	snapshot sessioncmd.HostSnapshot
	at       time.Time
	pending  bool
	err      error
}

type hostedPollTickMsg struct{}

type hostedPollResult struct {
	host     string
	snapshot sessioncmd.HostSnapshot
	at       time.Time
	err      error
}

type hostedAttachDone struct {
	host string
	err  error
}

// railHostNames is every configured host whose sessions belong in the rail,
// in the order they are drawn.
func (m *Model) railHostNames() []string {
	var names []string
	for name, host := range m.cfg.Hosts {
		if host.ShowsInRail() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// hostedTick keeps the snapshots fresh for as long as the board is open.
func (m *Model) hostedTick() tea.Cmd {
	if len(m.railHostNames()) == 0 {
		return nil
	}
	return tea.Tick(hostedRefreshInterval, func(time.Time) tea.Msg {
		return hostedPollTickMsg{}
	})
}

// pollHostedHosts asks every rail host for its sessions, skipping one whose
// last request has not come back: a worker that is down must not stack
// requests behind a slow connection.
func (m *Model) pollHostedHosts() tea.Cmd {
	names := m.railHostNames()
	if len(names) == 0 {
		return nil
	}
	if m.hosted.hosts == nil {
		m.hosted.hosts = make(map[string]hostedHostState, len(names))
	}
	var cmds []tea.Cmd
	for _, name := range names {
		state := m.hosted.hosts[name]
		if state.pending {
			continue
		}
		state.pending = true
		m.hosted.hosts[name] = state
		host := m.cfg.Hosts[name]
		cmds = append(cmds, func() tea.Msg {
			snapshot, err := remotehost.Sessions(host)
			return hostedPollResult{host: name, snapshot: snapshot, at: time.Now(), err: err}
		})
	}
	return tea.Batch(cmds...)
}

// applyHostedResult records one host's snapshot and redraws the rail around
// it. A failed pass keeps the last good rows: a session the operator can no
// longer see because SSH blinked is worse than one shown slightly stale, and
// the host's own error is carried on the row's meta.
func (m *Model) applyHostedResult(msg hostedPollResult) {
	if m.hosted.hosts == nil {
		m.hosted.hosts = map[string]hostedHostState{}
	}
	state := m.hosted.hosts[msg.host]
	state.pending = false
	state.err = msg.err
	if msg.err == nil {
		state.snapshot = msg.snapshot
		state.at = msg.at
	}
	m.hosted.hosts[msg.host] = state
	m.rebuildRows()
}

// mergeHostedSessions adds every rail host's last snapshot to the ungrouped
// sessions, so the list's own sort places them, and returns which host each
// added row came from. A host that never answered adds nothing; its status
// row speaks for it. An ID this board already holds is left out rather than
// drawn twice under one key.
func (m *Model) mergeHostedSessions(groups map[string][]store.Session, local map[string]store.Session) map[string]string {
	hostOf := map[string]string{}
	for _, name := range m.railHostNames() {
		state := m.hosted.hosts[name]
		if state.at.IsZero() {
			continue
		}
		for _, session := range state.snapshot.Sessions {
			if _, clash := local[session.ID]; clash {
				continue
			}
			if _, seen := hostOf[session.ID]; seen {
				continue
			}
			hostOf[session.ID] = name
			groups[""] = append(groups[""], hostedSession(session))
		}
	}
	return hostOf
}

// hostedStatusRows is one row for each rail host the board holds no session
// list from yet, so a worker that is still connecting or cannot be reached
// is on screen rather than silently missing. A host that has answered once
// draws its sessions instead, marked stale while later passes fail.
func (m *Model) hostedStatusRows() []treeRow {
	var rows []treeRow
	for _, name := range m.railHostNames() {
		if m.hosted.hosts[name].at.IsZero() {
			rows = append(rows, treeRow{host: name, hostHead: true})
		}
	}
	return rows
}

// hostedSession is the store row the rail draws for a snapshot entry. Only
// the fields the rail draws and sorts by are set: an ID that belongs to
// another board, a name, the state its own board last saved, and its clocks.
// The group stays empty, which is the level the row is drawn at.
func hostedSession(session sessioncmd.HostSession) store.Session {
	st := session.Status
	if !session.Running {
		// A row whose tmux is gone is dead whatever its last saved status
		// said, which is how the worker's own rail reads it too.
		st = status.Dead
	}
	name := session.Name
	if name == "" {
		name = session.ID
	}
	return store.Session{
		ID: session.ID, Name: name, Status: st,
		CreatedAt: session.CreatedAt, LastStatusAt: session.LastStatusAt, OperatorAt: session.OperatorAt,
	}
}

// hostedHostErrs is the hosts whose last pass failed, which their rows read
// as stale.
func (m *Model) hostedHostErrs() map[string]error {
	errs := map[string]error{}
	for name, state := range m.hosted.hosts {
		if state.err != nil {
			errs[name] = state.err
		}
	}
	return errs
}

// hostedRowAction answers an action pressed while the cursor is on a row
// from a linked worker, and reports whether it did. The list is what is
// allowed rather than what is denied, so a session action added later is
// refused here until somebody decides what it means on another machine --
// the same rule an artifact row follows.
//
// It sits at the head of runListAction rather than in handleKey, because the
// quick actions palette runs an action by name through that same switch:
// a command picked from the palette while the cursor is on a row from
// another board has to meet the same refusal its key would.
func (m *Model) hostedRowAction(action keymap.Action) (tea.Model, tea.Cmd, bool) {
	entry, ok := m.cursorRow()
	if !ok || !entry.isHosted() {
		return m, nil, false
	}
	if entry.hostHead {
		return m.hostedHeadAction(entry, action)
	}
	switch action {
	case keymap.Attach, keymap.Open:
		// ↵ attaches, as it does on the same row in the remote browser.
		return m, m.attachHosted(entry), true
	case keymap.StepIn, keymap.StepOut:
		// A hosted row has nothing to unfold or fold back into.
		return m, nil, true
	}
	if !hostedRowActions[action] {
		m.errBar.text = m.displayName(entry.sess) + " runs on " + entry.host +
			" and this board only reads it — attach to it there, or act on it from " +
			entry.host + "'s own board"
		return m, nil, true
	}
	return m, nil, false
}

// hostedHeadAction is hostedRowAction on a host's status row, which has no
// session to attach to and nothing to fold.
func (m *Model) hostedHeadAction(entry treeRow, action keymap.Action) (tea.Model, tea.Cmd, bool) {
	switch action {
	case keymap.Open, keymap.StepIn, keymap.StepOut:
		return m, nil, true
	}
	if action == keymap.Attach || !hostedRowActions[action] {
		m.errBar.text = entry.host + " is a linked host with no session list yet: its sessions " +
			"join the list once it answers"
		return m, nil, true
	}
	return m, nil, false
}

// hostedRowActions is what a hosted row lets through to the list: the
// actions that read no row of this board at all, plus attaching. Moving,
// searching, opening another screen and launching a new session are all
// things a person does *from* the rail rather than *to* the row, so they
// keep working wherever the cursor is.
var hostedRowActions = map[keymap.Action]bool{
	keymap.CursorUp: true, keymap.CursorDown: true,
	keymap.CursorTop: true, keymap.CursorBottom: true,
	// Attach is answered above, before this map is consulted.
	keymap.Attach:  true,
	keymap.FoldAll: true, keymap.Quit: true, keymap.ShowAllWork: true,
	keymap.NewSession: true, keymap.NewSessionForm: true, keymap.NewSessionPick: true, keymap.NewGroup: true,
	keymap.Search: true, keymap.ClearSearch: true, keymap.LegendPeek: true, keymap.Help: true,
	keymap.QuickActions: true,
	keymap.NameSweep:    true, keymap.TakeOver: true, keymap.Settings: true, keymap.Resize: true,
	keymap.ArchivedView: true, keymap.StatusFilter: true, keymap.ToolFilter: true,
	keymap.EmptyGroups: true, keymap.RecentSort: true, keymap.Triage: true, keymap.ToggleChrome: true,
	keymap.ToggleRail: true, keymap.RefreshCLIs: true,
	keymap.FoldRailDetails: true, keymap.FoldRailSystem: true, keymap.ExpandRecovery: true,
	keymap.FoldRailSessions: true, keymap.FoldRailReviews: true,
	keymap.LastPane:    true,
	keymap.Rescind:     true,
	keymap.UndoArchive: true,
	keymap.RestoreAll:  true,
	keymap.UnmuteAll:   true,
}

// attachHosted hands the terminal to the worker's tmux for this session
// until the operator detaches, exactly as the remote browser does.
func (m *Model) attachHosted(entry treeRow) tea.Cmd {
	host, ok := m.cfg.Hosts[entry.host]
	if !ok {
		m.errBar.text = entry.host + " is no longer in the config"
		return nil
	}
	name, id := entry.host, entry.sess.ID
	return tea.ExecProcess(remotehost.Attach(host, id), func(err error) tea.Msg {
		return hostedAttachDone{host: name, err: err}
	})
}

// finishHostedAttach refreshes the host the operator just left: they may
// have done anything while attached, and the snapshot they saw on the way in
// is the one thing the row must not still be showing.
func (m *Model) finishHostedAttach(msg hostedAttachDone) tea.Cmd {
	if msg.err != nil {
		m.errBar.text = "attach to " + msg.host + " failed: " + msg.err.Error()
	}
	if m.hosted.hosts != nil {
		state := m.hosted.hosts[msg.host]
		state.pending = false
		m.hosted.hosts[msg.host] = state
	}
	return m.pollHostedHosts()
}

// renderHostedEntry draws one row from another board: the same state dot the
// rail uses locally, the name in the hosted yellow rather than the board's
// own ink -- kept under the cursor, so the row says where it runs wherever
// it is -- and the host named in the meta so a row that is out of reach
// says so.
func (m *Model) renderHostedEntry(entry treeRow, selected bool, width int, pad, guides, trail, bg string) string {
	if entry.hostHead {
		return m.renderHostedStatus(entry, selected, width, pad, guides, trail, bg)
	}
	sess := entry.sess
	nameStyle := hostedNameStyle
	if selected {
		nameStyle = hostedSelectedNameStyle
	}
	dot := statusTint(sess.Status, statusGlyph(sess.Status))
	name := m.displayName(sess)
	head := pad + guides + dot + " " + nameStyle.Render(name)

	metaText := subtleText
	if selected {
		metaText = mutedText
	}
	state := sess.Status
	if err := m.hostedHostErrs()[entry.host]; err != nil {
		// The row is real; the reading of it is what failed. Said on the
		// row rather than only in the error bar, which the next keypress
		// clears.
		state = "stale"
	}
	meta := metaText(state+" · ") + hostedNameStyle.Render(entry.host)

	indent := metaIndent(pad, trail)
	room := width - railGutter - textfmt.Width(head) - 2 - textfmt.Width(meta)
	if room < 1 {
		head = ansi.Truncate(head, max(width-railGutter-2-textfmt.Width(meta), 1), "…")
	}
	if m.stackedRows() {
		return stackedRow(head, indent+meta, width, bg)
	}
	return paint(rowColumns(head, meta, width-railGutter), width, bg)
}

// renderHostedStatus draws the row standing in for a host with no session
// list: its name in the hosted yellow and what the board last heard from it.
func (m *Model) renderHostedStatus(entry treeRow, selected bool, width int, pad, guides, trail, bg string) string {
	nameStyle := hostedNameStyle
	if selected {
		nameStyle = hostedSelectedNameStyle
	}
	head := pad + guides + subtleText("◌") + " " + nameStyle.Render(entry.host) + subtleText(" · remote")
	meta := m.hostedState(entry.host)
	if m.stackedRows() {
		return stackedRow(head, metaIndent(pad, trail)+meta, width, bg)
	}
	return paint(rowColumns(head, meta, width-railGutter), width, bg)
}

// hostedState is what the board last heard from a host that has not
// answered: "connecting…" before the first pass comes back, "unreachable"
// once one has failed.
func (m *Model) hostedState(name string) string {
	if m.hosted.hosts[name].err != nil {
		return statusTint(status.Errored, "unreachable")
	}
	return subtleText("connecting…")
}
