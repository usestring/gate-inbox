package ui

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// An adopted pane is on the board but not the manager's: every action that
// needs to own the pane -- steering, hooks-backed status, a kill without a
// warning, the whole MCP surface a child is born with -- refuses it. Park
// already knows how to make such a row the manager's own: read the
// conversation off the agent's process, end the pane, relaunch it as a gi_
// session on that conversation. This does the same thing while the board is
// up, one pane at a time once it is idle and no client is attached, so no
// turn or unsubmitted input is lost to it.
//
// It runs when asked: a brings one pane in (adoptoffer.go), take over in
// quick actions brings every one. With outside panes set to "take them over
// once idle", every adopted pane is owed to it the moment the board sees
// it: the idle ones go on the next pass, the busy ones on the first pass
// that finds each idle.

type takeoverState struct {
	// pending is the set the background pass is still owed: adopted rows
	// that were busy or attached when they were queued, by id.
	pending map[string]bool
	// tried is every row a pass has already attempted in this run, so a
	// pane the takeover refuses is queued once, not again on every pass.
	tried map[string]bool
	// scanning is the pass reading its panes off the loop, nil when none
	// is. One reads at a time, so two cannot both decide to end one pane.
	scanning *takeoverScan
	// again is a pass asked for while one was scanning. It starts when
	// that one lands, and reports what it did if any asker wanted that.
	again, againReported bool
	// reportNext makes the next refresh's pass say what it did; see
	// takeoverOnNextPass.
	reportNext bool
}

var (
	errTakeoverWaiting = errors.New("adopted pane is still attached to a tmux client")
	errTakeoverMidTurn = errors.New("adopted pane's conversation is partway through a turn")
)

func (m *Model) paneUnattended(id string) bool {
	return paneUnattended(m.tmux, id)
}

func paneUnattended(driver *tmux.Driver, id string) bool {
	attached, err := driver.PaneState(id, "#{session_attached}")
	return err == nil && strings.TrimSpace(attached) == "0"
}

// adoptedCandidates is every live adopted agent pane on the board, idle
// rows first, then in the order the list shows them.
func (m *Model) adoptedCandidates() []store.Session {
	out := make([]store.Session, 0, len(m.sessions))
	for _, sess := range m.sessions {
		if sess.TmuxPaneID == "" || sess.Archived || sess.Status == status.Dead || m.isShell(sess.Tool) {
			continue
		}
		if _, known := m.cfg.Tools[sess.Tool]; !known {
			continue
		}
		out = append(out, sess)
	}
	sort.SliceStable(out, func(a, b int) bool {
		return takeoverReady(out[a]) && !takeoverReady(out[b])
	})
	return out
}

// takeoverReady says a pane can be restarted without losing anything: the
// agent is resting at its prompt. A working pane would lose its turn, a
// waiting one the question it is asking, a finished one the alert the
// operator has not read yet.
func takeoverReady(sess store.Session) bool {
	return sess.Status == status.Idle
}

// takeOverAdopted is take over: every adopted pane on the board now, owed
// to the takeover at once whatever the setting says, including one an
// earlier pass refused, since pressing the key is asking again.
func (m *Model) takeOverAdopted() (tea.Model, tea.Cmd) {
	candidates := m.adoptedCandidates()
	if len(candidates) == 0 {
		m.errBar.text = "no adopted panes to take over: every session on the board is already the manager's"
		return m, nil
	}
	m.errBar.text = ""
	for _, sess := range candidates {
		delete(m.takeover.tried, sess.ID)
		m.oweTakeover(sess.ID)
	}
	return m, m.takeoverPass(true)
}

// oweTakeover adds one row to the set the background pass is owed.
func (m *Model) oweTakeover(id string) {
	if m.takeover.pending == nil {
		m.takeover.pending = map[string]bool{}
	}
	m.takeover.pending[id] = true
}

// autoTakeover owes the pass every adopted pane it has not tried yet, when
// outside panes are set to be taken over. Only a real
// startup does this: a Model built without Init takes nothing on its own.
func (m *Model) autoTakeover() {
	if !m.restoreArmed || m.outsidePanesMode() != paneRelaunch {
		return
	}
	for _, sess := range m.adoptedCandidates() {
		if !m.takeover.tried[sess.ID] {
			m.oweTakeover(sess.ID)
		}
	}
}

// takeoverResult is what one pass did: rows moved, rows still owed, and
// the rows it refused, each with its reason.
type takeoverResult struct {
	taken  int
	owed   int
	failed []string
}

// takeoverScan is one pass's reads: the rows it found idle, as the loop saw
// them, and the tool each one runs.
type takeoverScan struct {
	rows []takeoverRow
	// reported is a pass someone asked for, which says what it did even
	// when nothing moved. The refresh's own pass speaks only when it did.
	reported bool
}

type takeoverRow struct {
	sess store.Session
	tool config.Tool
	// known is a tool still in the configuration.
	known bool
}

// takeoverPlan is what the reads found for one row: the conversation and
// directory to relaunch it on, or why it cannot move yet.
type takeoverPlan struct {
	sess        store.Session
	convID, cwd string
	// promote is a row whose id already resolves to the manager's own
	// session: only its adopted pane id was left behind.
	promote bool
	// transcript is a claude's conversation file, which the kill reads once
	// more: a turn opened since the scan is not ended.
	transcript string
	err        error
}

// takeoverScannedMsg is a pass's reads coming back to the loop.
type takeoverScannedMsg struct {
	scan  *takeoverScan
	plans []takeoverPlan
}

// takeoverPass starts a pass over every pending row that is idle now. It
// picks the rows on the loop and reads their panes off it: the process
// table, Claude Code's session files and the tmux reads are a whole-machine
// walk plus a fork or two per pane, and a pass that finds a pane busy is
// back on the next refresh to read it all again. takeoverScanned acts on
// what comes back. reported asks for the outcome on the status bar even
// when nothing moved.
func (m *Model) takeoverPass(reported bool) tea.Cmd {
	m.autoTakeover()
	reported = reported || m.takeover.reportNext
	m.takeover.reportNext = false
	if len(m.takeover.pending) == 0 {
		return nil
	}
	if m.takeover.scanning != nil {
		m.takeover.again = true
		m.takeover.againReported = m.takeover.againReported || reported
		return nil
	}
	focused := m.focusedTakeoverID()
	scan := &takeoverScan{reported: reported}
	for _, sess := range m.sessions {
		if !m.takeover.pending[sess.ID] || sess.ID == focused {
			continue
		}
		if sess.TmuxPaneID == "" || sess.Archived || sess.Status == status.Dead {
			// Already the manager's, or gone on its own: nothing is owed.
			delete(m.takeover.pending, sess.ID)
			continue
		}
		if takeoverReady(sess) {
			tool, known := m.cfg.Tools[sess.Tool]
			scan.rows = append(scan.rows, takeoverRow{sess: sess, tool: tool, known: known})
		}
	}
	if len(scan.rows) == 0 {
		if reported {
			m.reportTakeover(takeoverResult{owed: len(m.takeover.pending)})
		}
		return nil
	}
	m.takeover.scanning = scan
	return m.takeoverScanCmd(scan)
}

// takeoverOnNextPass asks for a reported pass from a handler that has no
// command to return: the refresh it pokes runs the pass.
func (m *Model) takeoverOnNextPass() {
	m.takeover.reportNext = true
	m.requestRefresh()
}

// focusedTakeoverID is the row open in the focus view, which waits for the
// operator to leave it.
func (m *Model) focusedTakeoverID() string {
	if m.mode != modeFocus {
		return ""
	}
	if sess, ok := m.selected(); ok {
		return sess.ID
	}
	return ""
}

// takeoverScanCmd reads each row's pane off the loop. It holds the driver,
// never the model.
func (m *Model) takeoverScanCmd(scan *takeoverScan) tea.Cmd {
	driver := m.tmux
	return func() tea.Msg {
		// One read of the process table and of Claude Code's session files
		// for the whole batch, and only once a claude needs them: both are
		// the same for every pane in it.
		var procs *adopt.ProcTable
		var claude []convo.ClaudeSession
		read := func() (*adopt.ProcTable, []convo.ClaudeSession) {
			if procs == nil {
				procs = readProcTable()
				claude = convo.LiveClaudeSessions(convo.ClaudeHome())
			}
			return procs, claude
		}
		plans := make([]takeoverPlan, 0, len(scan.rows))
		for _, row := range scan.rows {
			plans = append(plans, readTakeover(driver, row, read))
		}
		return takeoverScannedMsg{scan: scan, plans: plans}
	}
}

// readTakeover finds what one row would be relaunched on, without changing
// anything: the conversation is read off the agent's process while it is
// still up. Its refusals are the takeover's own: a pane in use waits, one
// that can never move says why.
func readTakeover(driver *tmux.Driver, row takeoverRow, procTable func() (*adopt.ProcTable, []convo.ClaudeSession)) takeoverPlan {
	sess, tool := row.sess, row.tool
	plan := takeoverPlan{sess: sess, convID: sess.AgentSessionID, cwd: sess.Cwd}
	switch {
	case !paneUnattended(driver, sess.ID):
		plan.err = errTakeoverWaiting
		return plan
	case !row.known:
		plan.err = fmt.Errorf("tool %s is no longer configured", sess.Tool)
		return plan
	case tool.Shell:
		plan.err = fmt.Errorf("%s is a shell, not an agent", sess.Name)
		return plan
	case !driver.Exists(sess.ID):
		plan.err = fmt.Errorf("its pane is already gone")
		return plan
	}
	if _, adopted := driver.AdoptedTarget(sess.ID); !adopted {
		// Exists found gi_<id>: the row was relaunched under the manager and
		// only its adopted pane id was left behind.
		plan.promote = true
		return plan
	}
	if sess.Tool == "claude" {
		if pid, err := driver.PanePID(sess.ID); err == nil && pid != 0 {
			procs, claude := procTable()
			if session, ok := convo.ClaudeSessionInTree(claude, procs.PIDs(int32(pid))); ok {
				plan.convID = session.SessionID
				if session.Cwd != "" {
					plan.cwd = session.Cwd
				}
			}
		}
	} else if store, ok := convo.PiStoreFor(sess.Tool, tool.SessionStore); ok {
		if id, convCwd, ok := store.ConversationInPane(sess.Cwd); ok {
			plan.convID, plan.cwd = id, convCwd
		}
	}
	// A tool that resumes by id needs the id: relaunching on its continue
	// command would resume the directory's most recent conversation, which
	// is the wrong one whenever panes share a checkout, and the pane would
	// already be gone. Better to leave it where it is and say so.
	if plan.convID == "" && tool.ResumeByIDCommand != "" {
		plan.err = fmt.Errorf("no conversation id could be read off its process, left in its pane")
		return plan
	}
	if !isDir(plan.cwd) {
		plan.err = fmt.Errorf("working directory no longer exists: %s", plan.cwd)
		return plan
	}
	// Idle can be wrong at the moment that matters most. The scan files a new
	// row as idle before any poll has read its screen, so a session launched
	// with its prompt on the command line is taken over while its first
	// request is in flight. The resumed conversation then ends on an
	// unanswered prompt, and Claude Code waits for someone to type "continue".
	// The transcript says whether a turn is still running, so wait for it.
	if sess.Tool == "claude" && plan.convID != "" {
		plan.transcript = convo.TranscriptFor(convo.ClaudeHome(), plan.convID, plan.cwd)
		if plan.transcript == "" || convo.ClaudeTurnOpen(plan.transcript) {
			plan.err = errTakeoverMidTurn
		}
	}
	return plan
}

// takeoverScanned acts on a pass's reads. They can be stale by now: a row
// archived, let go of, focused or busy again since, or its pane replaced,
// is left alone, and only a row the loop still owes and still sees idle on
// the same pane is ended. The kill itself checks the pane once more.
func (m *Model) takeoverScanned(msg takeoverScannedMsg) tea.Cmd {
	if m.takeover.scanning != msg.scan {
		return nil
	}
	m.takeover.scanning = nil
	result := m.applyTakeoverPlans(msg.plans)
	if msg.scan.reported || result.taken > 0 || len(result.failed) > 0 {
		m.reportTakeover(result)
	}
	var next []tea.Cmd
	if result.taken > 0 {
		// The relaunched rows are the manager's now; their markers go.
		next = append(next, m.syncAdoptedHooks(time.Now()))
	}
	if m.takeover.again {
		reported := m.takeover.againReported
		m.takeover.again, m.takeover.againReported = false, false
		next = append(next, m.takeoverPass(reported))
	}
	return tea.Batch(next...)
}

func (m *Model) applyTakeoverPlans(plans []takeoverPlan) takeoverResult {
	var result takeoverResult
	if m.takeover.tried == nil {
		m.takeover.tried = map[string]bool{}
	}
	focused := m.focusedTakeoverID()
	for _, plan := range plans {
		id := plan.sess.ID
		if !m.takeover.pending[id] {
			continue
		}
		sess, ok := m.sessionByID(id)
		if !ok || sess.TmuxPaneID == "" || sess.Archived || sess.Status == status.Dead {
			delete(m.takeover.pending, id)
			continue
		}
		if sess.TmuxSocket != plan.sess.TmuxSocket || sess.TmuxPaneID != plan.sess.TmuxPaneID ||
			sess.ID == focused || !takeoverReady(sess) {
			continue
		}
		err := plan.err
		if err == nil {
			err = m.takeOver(sess, plan)
		}
		if err != nil {
			if errors.Is(err, errTakeoverWaiting) || errors.Is(err, errTakeoverMidTurn) {
				continue
			}
			delete(m.takeover.pending, id)
			m.takeover.tried[id] = true
			result.failed = append(result.failed, fmt.Sprintf("%s: %v", sess.Name, err))
			logging.Warn("takeover failed", "session", id, "name", sess.Name, logging.Err(err))
			continue
		}
		delete(m.takeover.pending, id)
		m.takeover.tried[id] = true
		result.taken++
		logging.Info("took over an adopted pane", "session", id, "name", sess.Name, "tool", sess.Tool)
	}
	result.owed = len(m.takeover.pending)
	if result.taken > 0 {
		m.requestRefresh()
	}
	return result
}

// reportTakeover puts a pass's outcome on the status bar: what moved, what
// is still owed, and the first failure by name.
func (m *Model) reportTakeover(result takeoverResult) {
	if result.taken == 0 && result.owed == 0 && len(result.failed) == 0 {
		return
	}
	var parts []string
	if result.taken > 0 {
		parts = append(parts, fmt.Sprintf("took over %d adopted %s", result.taken, plural(result.taken, "session", "sessions")))
	}
	if result.owed > 0 {
		parts = append(parts, fmt.Sprintf("%d %s until %s idle and unattended", result.owed, plural(result.owed, "waits", "wait"), plural(result.owed, "its pane is", "their panes are")))
	}
	if len(result.failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d left in %s pane (%s)", len(result.failed), plural(len(result.failed), "its", "their"), result.failed[0]))
		m.errBar.text = strings.Join(parts, "; ")
		return
	}
	if result.taken > 0 && result.owed == 0 {
		parts = append(parts, "every adopted pane is the manager's now")
	}
	m.reportDone(strings.Join(parts, "; "))
}

// takeOver makes one adopted row the manager's own, on what readTakeover
// found: the pane is ended the way a confirmed archive ends it, the row is
// promoted, and the session relaunched under its own id on that
// conversation, with the hooks and environment a spawned session gets. A
// relaunch that fails leaves the row dead and promoted, where v revives it:
// the pane is already gone, and a dead managed row is what park leaves too.
func (m *Model) takeOver(sess store.Session, plan takeoverPlan) error {
	if plan.promote {
		return m.promoteAdoptedRow(sess)
	}
	convID, cwd := plan.convID, plan.cwd
	if err := m.endSession(sess, func(id string) error {
		// The kill runs with the poll paused, so nothing is typed into the
		// pane between this look and the kill. The reads behind the plan
		// were taken before that, off the loop.
		if !m.paneUnattended(id) {
			return errTakeoverWaiting
		}
		if plan.transcript != "" && convo.ClaudeTurnOpen(plan.transcript) {
			return errTakeoverMidTurn
		}
		return m.tmux.KillAdopted(id)
	}); err != nil {
		return err
	}
	m.tmux.Release(sess.ID)
	if err := m.store.PromoteAdopted(sess.ID, cwd, convID); err != nil {
		return err
	}
	promoted := sess
	promoted.TmuxSocket, promoted.TmuxPaneID = "", ""
	promoted.Cwd, promoted.AgentSessionID = cwd, convID
	promoted.Status = status.Dead
	for i := range m.sessions {
		if m.sessions[i].ID == sess.ID {
			m.sessions[i] = promoted
		}
	}
	return m.reviveSession(promoted)
}
