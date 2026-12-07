package ui

import (
	"slices"
	"strings"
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
		if host.Rail {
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

// hostedRows is every rail host's sessions, host by host and by name within
// one, as rows the list can draw and the cursor can land on.
func (m *Model) hostedRows() []treeRow {
	var rows []treeRow
	for _, name := range m.railHostNames() {
		state := m.hosted.hosts[name]
		sessions := slices.Clone(state.snapshot.Sessions)
		slices.SortStableFunc(sessions, func(a, b sessioncmd.HostSession) int {
			return strings.Compare(m.hostedLabel(a), m.hostedLabel(b))
		})
		for _, session := range sessions {
			rows = append(rows, treeRow{host: name, sess: hostedSession(name, session)})
		}
	}
	return rows
}

// hostedSession is the store row the rail draws for a snapshot entry. Only
// the fields the rail reads are set: an ID that belongs to another board, a
// name, and the state its own board last saved.
func hostedSession(host string, session sessioncmd.HostSession) store.Session {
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
	return store.Session{ID: session.ID, Name: name, Status: st, Group: host}
}

// hostedLabel is what a hosted row is found by: its name, or its ID when the
// session never got one.
func (m *Model) hostedLabel(session sessioncmd.HostSession) string {
	if session.Name != "" {
		return strings.ToLower(session.Name)
	}
	return session.ID
}

// hostedHostErrs is the hosts whose last pass failed, for the summary line
// the rail draws above them.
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
	if action == keymap.Attach {
		return m, m.attachHosted(entry), true
	}
	if !hostedRowActions[action] {
		m.errBar.text = m.displayName(entry.sess) + " runs on " + entry.host +
			" and this board only reads it — attach to it there, or act on it from " +
			entry.host + "'s own board"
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
// rail uses locally, the name in the host tint rather than the board's own,
// and the host named in the meta so a row that is out of reach says so.
func (m *Model) renderHostedEntry(entry treeRow, selected bool, width int, pad, guides, trail, bg string) string {
	sess := entry.sess
	nameStyle := hostedNameStyle
	if selected {
		nameStyle = selectedNameStyle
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
	meta := metaText(state + " · " + entry.host)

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
