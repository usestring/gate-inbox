package ui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// An adopted agent never loaded what a launch carries: its environment, its
// hooks, its MCP server. What can reach it anyway -- the global hooks and MCP
// relay in a claude's user settings, and the board's own CLI run from its
// shell -- answers for its pane once the board says which row it is
// (hooks.SyncAdopted). This keeps those markers in step with the board: one
// for every live adopted agent, none for anything else, so a pane let go of,
// archived or taken over stops speaking as the row it was.

// adoptedHooksEvery bounds how stale a marker can be. An agent restarted by
// hand inside its adopted pane has a new pid, which only a fresh look finds.
const adoptedHooksEvery = 15 * time.Second

// adoptedHooksRetry is how soon a sync that could not mark every adopted
// claude tries again.
const adoptedHooksRetry = 2 * time.Second

type adoptedHooksState struct {
	last time.Time
	// key is the adopted rows the last sync covered; a change in them syncs
	// at once rather than on the next tick.
	key    string
	synced bool
	// running is the sync working off the loop, nil when none is. One runs
	// at a time: two could finish out of order, and the older one's markers
	// would win.
	running *adoptedHooksSync
}

// adoptedHooksSync is one sync's input: the rows the loop saw when it
// started. The process walk, the pane reads and the marker writes happen
// off the loop, so a board with adopted panes does not stall on them every
// interval.
type adoptedHooksSync struct {
	rows []adoptedAgentRow
	at   time.Time
}

// adoptedHooksSyncedMsg is a sync finishing: how many of its rows got a
// marker.
type adoptedHooksSyncedMsg struct {
	sync   *adoptedHooksSync
	marked int
}

// readProcTable is the whole-machine process walk both adopted-pane passes
// read the agents off. A test counts it to see where it runs.
var readProcTable = adopt.NewProcTable

// adoptedAgentRows is every live adopted row running an agent: any
// configured tool with a command that is not a shell, the same tools a scan
// adopts.
func (m *Model) adoptedAgentRows() []adoptedAgentRow {
	var rows []adoptedAgentRow
	for _, sess := range m.sessions {
		if sess.TmuxPaneID == "" || sess.Archived || sess.Status == status.Dead {
			continue
		}
		tool, ok := m.cfg.Tools[sess.Tool]
		if !ok || tool.Shell || tool.Command == "" {
			continue
		}
		rows = append(rows, adoptedAgentRow{
			id: sess.ID, socket: sess.TmuxSocket, pane: sess.TmuxPaneID,
			tool: sess.Tool, command: tool.Command, conversation: sess.AgentSessionID,
			claude: tool.StatusSource == hooks.StatusSourceClaude,
		})
	}
	return rows
}

type adoptedAgentRow struct {
	id, socket, pane string
	// tool and command are the row's configured tool and its launch
	// command, which names the program to look for in the pane.
	tool, command string
	// conversation is the agent's own conversation id the row is bound to,
	// which a non-claude marker carries for opencode's global plugin.
	conversation string
	// claude is a hooks-driven claude, found by its session file rather
	// than its command line, whose marker the global hooks read.
	claude bool
}

// syncAdoptedHooks starts a sync when the adopted rows changed or the last
// sync is old. A board with no adopted agent clears what an earlier run left
// once and then costs nothing. Only the decision is made here, on the loop:
// the returned command does the work, and adoptedHooksSynced takes its
// answer.
func (m *Model) syncAdoptedHooks(now time.Time) tea.Cmd {
	if m.hooks == nil || m.tmux == nil {
		return nil
	}
	state := &m.adoptedHooks
	if state.running != nil {
		// The rows are read again when it lands, so a change made meanwhile
		// is synced then.
		return nil
	}
	rows := m.adoptedAgentRows()
	key := adoptedHooksKey(rows)
	if state.synced && key == state.key && (len(rows) == 0 || now.Sub(state.last) < adoptedHooksEvery) {
		return nil
	}
	state.synced, state.key, state.last = true, key, now
	state.running = &adoptedHooksSync{rows: rows, at: now}
	return m.adoptedHooksCmd(state.running)
}

func adoptedHooksKey(rows []adoptedAgentRow) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, row.id+"@"+row.socket+row.pane+"#"+row.conversation)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// adoptedHooksCmd is the sync itself. It holds the driver and the hook
// manager, never the model.
func (m *Model) adoptedHooksCmd(sync *adoptedHooksSync) tea.Cmd {
	driver, manager := m.tmux, m.hooks
	return func() tea.Msg {
		var panes []hooks.AdoptedPane
		if len(sync.rows) > 0 {
			procs := readProcTable()
			var claude []convo.ClaudeSession
			if slices.ContainsFunc(sync.rows, func(row adoptedAgentRow) bool { return row.claude }) {
				claude = convo.LiveClaudeSessions(convo.ClaudeHome())
			}
			for _, row := range sync.rows {
				if pane, ok := adoptedPane(driver, row, procs, claude); ok {
					panes = append(panes, pane)
				}
			}
		}
		if err := manager.SyncAdopted(panes); err != nil {
			logging.Warn("adopted hook markers not synced", logging.Err(err))
		}
		return adoptedHooksSyncedMsg{sync: sync, marked: len(panes)}
	}
}

// adoptedHooksSynced takes a finished sync back on the loop. A row archived,
// let go of or taken over while it ran may still have been marked: the rows
// are read again here, and a change starts the next sync at once rather
// than an interval later.
func (m *Model) adoptedHooksSynced(msg adoptedHooksSyncedMsg) tea.Cmd {
	state := &m.adoptedHooks
	if state.running != msg.sync {
		return nil
	}
	state.running = nil
	if msg.marked < len(msg.sync.rows) && state.last.Equal(msg.sync.at) {
		// A claude adopted the moment it started may not have written the
		// session file its marker is read from yet. Look again soon rather
		// than leaving its hooks quiet for a whole interval.
		state.last = msg.sync.at.Add(adoptedHooksRetry - adoptedHooksEvery)
	}
	return m.syncAdoptedHooks(time.Now())
}

// adoptedPane reads what the marker's readers will see: the server pid
// behind $TMUX, and the agent process. A claude is the one whose session file
// names a pid in the pane's tree, the claude its hooks are children of; any
// other agent is the process in that tree whose command line runs its tool,
// the evidence adoption itself went on. A pane whose agent cannot be found
// gets no marker, and nothing speaks as its row.
func adoptedPane(driver *tmux.Driver, row adoptedAgentRow, procs *adopt.ProcTable, claude []convo.ClaudeSession) (hooks.AdoptedPane, bool) {
	out, err := driver.PaneState(row.id, "#{pid} #{pane_pid}")
	if err != nil {
		return hooks.AdoptedPane{}, false
	}
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return hooks.AdoptedPane{}, false
	}
	server, err1 := strconv.Atoi(fields[0])
	panePID, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return hooks.AdoptedPane{}, false
	}
	if row.claude {
		session, ok := convo.ClaudeSessionInTree(claude, procs.PIDs(int32(panePID)))
		if !ok {
			return hooks.AdoptedPane{}, false
		}
		return hooks.AdoptedPane{ID: row.id, ServerPID: server, PaneID: row.pane, AgentPID: session.PID}, true
	}
	agent, ok := procs.ProgramPID(int32(panePID), row.command, row.tool)
	if !ok {
		return hooks.AdoptedPane{}, false
	}
	return hooks.AdoptedPane{ID: row.id, ServerPID: server, PaneID: row.pane, AgentPID: agent, Tool: row.tool, Conversation: row.conversation}, true
}
