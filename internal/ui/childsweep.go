package ui

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/closecmd"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// sweepFinishedChildren archives the children that are over. A fan-out of
// eight leaves eight exited rows behind it, and a person clearing them by
// hand is the bloat this is here to stop -- so the facts that say a child is
// done are read on every poll pass rather than waited on.
//
// Over means the pane has exited, or -- the one case where the sweep ends a
// live agent -- the child finished and its spawner has taken the finish in
// and left it alone for the grace window. A child hibernation ended after it
// finished is over on the same evidence; it only has no pane left to end. A
// report or a rest on its own is not enough: ending a child because a report
// was delivered or a window passed is how eight working children of one
// parent were killed on 2026-09-11, seconds after each sent an interim update
// and came to rest. Those children were finished on the screen but their
// spawner had not absorbed the finish; see store.RetirableChildren for what
// counts, and retireFinishedChildren for what else holds a child back.
//
// It runs on the poll clock rather than the archive sweep's half-hourly one:
// a child that has exited and reported back is finished business the moment
// the report lands, and leaving it on the list until the next slow sweep is
// the same bloat half an hour later.
//
// What it asks is not cheap, and none of it is the model's to answer. The
// store query runs a correlated subquery per candidate over the single
// connection the whole program shares, and every candidate then cost a
// has-session fork to a tmux server this board shares with every pane on it
// -- measured on the operator's board at a median of 1.4 seconds for the ones
// that go slow at all, against 5.8ms for the ones that do not. A held
// candidate is asked again every pass, so those forks ran steadily on a board
// that kept a few; each half of the sweep now reads the server's sessions
// once, when its first candidate needs them (tmux.SessionSet). Asking all of
// that on the event loop let the poll clock, rather than the operator, decide
// when the board would stop answering. So the sweep is a command now: the
// questions are asked on a command goroutine and only the answer comes back
// here, where the rows may be written.
//
// What that costs is one frame. A child this sweep files leaves the list on
// the pass after the one that noticed rather than on the same one, which
// against a window measured in half hours is not a difference anybody can
// see.
func (m *Model) sweepFinishedChildren() tea.Cmd {
	if m.store == nil {
		return nil
	}
	// One sweep out at a time. The poll clock is faster than a sweep that has
	// to wait out a busy tmux server, and a later pass arming a second would
	// queue a fresh set of forks behind the set already stuck, which is the
	// shape that makes a slow server slower.
	if m.childSweeping {
		return nil
	}
	// Read here, on the loop, because the row set is the model's. Everything
	// below belongs to the store and to tmux, and is read on their own time.
	rows := slices.Clone(m.sessions)
	known := make(map[string]int, len(rows))
	for i, sess := range rows {
		known[sess.ID] = i
	}
	m.childSweeping = true
	st, driver := m.store, m.tmux
	window := m.childAutoArchiveAfter()
	cutoff := time.Now().Add(-window)
	retire := !m.cfg.Children.KeepFinished
	dryRun := m.cfg.Children.DryRun
	grace := m.childFinishedGrace()
	cfg := m.cfg
	owned := maps.Clone(m.extOwned)
	shells := m.shellTools()
	var tracker *agentsession.Background
	if m.poller != nil {
		tracker = m.poller.background
	}
	if m.childHolds == nil {
		m.childHolds = &childHoldLog{}
	}
	holds := m.childHolds
	return func() tea.Msg {
		held := map[string]string{}
		defer holds.keep(held)
		var retiring []store.RetirableChild
		if retire {
			// One view of the process tree for the whole pass, read only as
			// far as the held children's panes reach; see agentsession.Procs.
			procs := agentsession.NewProcs()
			alive := driver.SessionSet()
			found, err := st.RetirableChildren(time.Now().Add(-grace))
			if err != nil {
				return childSweptMsg{err: err}
			}
			for _, child := range found {
				index, ok := known[child.ID]
				if !ok || owned[child.ID] {
					continue
				}
				if retireHeld(rows, child.ID, shells) {
					continue
				}
				if child.Hibernated {
					// Hibernation already ended the agent, and refused to
					// while it had background work or was a terminal, so
					// there is no pane left to ask about. One that is up
					// again is a wake the row has not caught up with.
					if alive.Exists(child.ID) {
						continue
					}
				} else {
					// A finished row over a pane that has gone is the exited
					// case, which the query above files once the poller writes
					// it dead.
					if !alive.Exists(child.ID) {
						continue
					}
					// A terminal reads idle from the moment it opens, so its
					// rest says nothing about whether a command is still
					// running in it.
					if shells[rows[index].Tool] {
						if busy := terminalBusy(rows[index].ID, driver.PanePID, procs); busy > 0 {
							holds.level(held, "terminal busy", child.ID, fmt.Sprint(busy))(
								"child sweep held a terminal whose shell is still running a command",
								"session", child.ID, "processes", busy)
							continue
						}
					}
					if pending, live := childBackgroundWork(tracker, rows[index], driver.PanePID, procs); len(pending) > 0 || live > 0 {
						holds.level(held, "background work", child.ID, fmt.Sprint(pending, live))(
							"child sweep held a finished child whose background work is still running",
							"session", child.ID, "tasks", pending, "shells", live)
						continue
					}
				}
				if !dryRun {
					logging.Info("child sweep retiring a finished child",
						"session", child.ID, "absorbed", child.Via, "absorbedAt", child.AbsorbedAt,
						"grace", grace, "hibernated", child.Hibernated)
				}
				retiring = append(retiring, child)
			}
		}
		children, err := st.AutoArchivableChildren(cutoff)
		if err != nil {
			return childSweptMsg{err: err}
		}
		filed := make([]string, 0, len(children))
		filedWhy := map[string][]string{}
		var plans []childClosurePlan
		// A listing of its own rather than the one above: that half can
		// spend a while reading process trees, and this half is the one
		// that files rows on what the listing says.
		alive := driver.SessionSet()
		for _, child := range children {
			index, ok := known[child.ID]
			if !ok {
				continue
			}
			// A row reading dead with a pane still up is a status the poller
			// has not caught up with. The pane is the fact; the row waits.
			if alive.Exists(child.ID) {
				holds.level(held, "dead row", child.ID, "")(
					"child sweep left a dead row whose pane is still up",
					"session", child.ID)
				continue
			}
			// The terminals nested under the child go with it, as they do
			// under x. This sweep ends nothing that is still running, so a
			// live one holds the child back until its shell exits; filing
			// the child alone would strand that shell under a row that had
			// gone.
			shellsUnder, terminalUp := nestedShells(rows, child.ID, shells, alive.Exists)
			if terminalUp {
				holds.level(held, "terminal up", child.ID, "")(
					"child sweep left an exited child whose terminal is still up",
					"session", child.ID)
				continue
			}
			if dryRun {
				plans = append(plans, newChildClosurePlan(rows[index], "exited", child.Reason, shellsUnder))
				continue
			}
			logging.Info("child sweep archived an exited child",
				"session", child.ID, "reason", child.Reason, "window", window, "terminals", len(shellsUnder))
			why := childSweepReason(child.Reason)
			for _, id := range append(shellsUnder, child.ID) {
				if !slices.Contains(filed, id) {
					filed = append(filed, id)
					filedWhy[why] = append(filedWhy[why], id)
				}
			}
		}
		if len(filed) == 0 {
			return childSweptMsg{retire: retiring, plans: plans}
		}
		missing, err := st.ArchiveKilled(filed, nil)
		if err != nil {
			return childSweptMsg{err: err}
		}
		for reason, ids := range filedWhy {
			if err := st.RecordArchiveReason(ids, reason); err != nil {
				logging.Warn("archive reason not recorded", "sessions", len(ids), logging.Err(err))
			}
		}
		// An exited child never ran its session-end hooks if it crashed or
		// was ended from outside, so its close command runs here.
		var closed []store.Session
		for _, id := range filed {
			if row, ok := rowByID(rows, id); ok && !slices.Contains(missing, id) {
				closed = append(closed, row)
			}
		}
		sessionClosed(cfg, closecmd.ReasonArchived, closed...)
		return childSweptMsg{filed: filed, missing: missing, retire: retiring}
	}
}

// childHoldLog remembers what each child was last held or left for, so a hold
// is logged at info when it starts or changes rather than on every pass it
// lasts: a child with a shell left running wrote the same line every few
// seconds, 2,147 times for one child in an afternoon. Each kind of hold the
// sweep has is remembered apart, since one child can be held for one reason
// and then another.
//
// Only sweep commands touch it, one at a time (childSweeping), but each runs
// on a goroutine of its own, so it carries its own lock rather than lean on
// that ordering.
type childHoldLog struct {
	mu   sync.Mutex
	last map[string]string
}

// level is how to log a hold of id of this kind for why: at info when the last
// sweep did not log the same one, at debug while it stands. It records the
// hold in held, which the sweep hands to keep when it ends.
func (l *childHoldLog) level(held map[string]string, kind, id, why string) func(string, ...any) {
	key := kind + " " + id
	held[key] = why
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, logged := l.last[key]; logged && last == why {
		return logging.Debug
	}
	return logging.Info
}

// keep replaces the remembered holds with this sweep's: a child no longer
// held is forgotten, so a hold that starts again is logged again.
func (l *childHoldLog) keep(held map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = held
}

// childSweptMsg is what one sweep found, carried back to the event loop
// because that is the only place the rows may be written.
type childSweptMsg struct {
	filed   []string
	missing []string
	// retire is the finished children to end and file. The landing checks
	// each against the rows on the loop, then hands the teardown to a
	// command of its own (childRetiredMsg).
	retire []store.RetirableChild
	plans  []childClosurePlan
	err    error
}

// childRetiredMsg is the teardown of the finished children a sweep chose,
// done off the loop and carried back to be put on the board.
type childRetiredMsg struct {
	runs    []*archiveRun
	results []archiveResult
}

// applyChildSweep lands a finished sweep. It frees the next one to go out,
// unless it sent finished children to be ended: then the sweep stays out
// until childRetiredMsg lands, so a second sweep cannot choose them again.
func (m *Model) applyChildSweep(msg childSweptMsg) tea.Cmd {
	m.childSweeping = false
	if msg.err != nil {
		m.errBar.text = "child sweep: " + msg.err.Error()
		return nil
	}
	if len(msg.filed) > 0 {
		m.markArchivedLocally(msg.filed, msg.missing)
	}
	runs, plans := m.retireFinishedChildren(msg.retire)
	if m.cfg.Children.DryRun {
		if err := m.recordChildClosurePlans(append(msg.plans, plans...)); err != nil {
			m.errBar.text = "child sweep dry run: " + err.Error()
		}
	}
	if len(msg.filed) > 0 {
		m.rebuildRows()
	}
	if len(runs) == 0 {
		return nil
	}
	m.childSweeping = true
	return func() tea.Msg {
		results := make([]archiveResult, len(runs))
		for i, run := range runs {
			results[i] = run.execute()
		}
		return childRetiredMsg{runs: runs, results: results}
	}
}

// applyChildRetired puts the finished children's teardown on the board and
// frees the next sweep.
func (m *Model) applyChildRetired(msg childRetiredMsg) {
	m.childSweeping = false
	retired := false
	for i, run := range msg.runs {
		res := msg.results[i]
		if res.skipped {
			logging.Info("child sweep left a finished child that went back to work", "session", run.recheckID)
			continue
		}
		if text := m.landArchive(run, res); text != "" {
			m.errBar.text = "child sweep: " + text
			continue
		}
		logging.Info("child sweep archived a finished child", "session", run.recheckID, "with", len(run.sessions)-1)
		retired = true
	}
	if retired {
		m.rebuildRows()
	}
}

// retireFinishedChildren decides which finished children the sweep found are
// to be ended and filed, with whatever sits under it, through the same
// teardown x uses: the screen is kept, the row goes to the archived view
// where u restores it, and the retention sweep deletes it a week on.
//
// Everything is asked again against the rows as they are now, since the
// sweep read them a frame ago: a child sent a follow-up in between is
// working, and one of its own children may have started.
//
// It decides only. The teardown is tmux kills behind the poller's lock and
// store writes, so it goes back off the loop as the returned runs (see
// applyChildSweep); each run reads its child's row once more before ending
// anything.
func (m *Model) retireFinishedChildren(children []store.RetirableChild) ([]*archiveRun, []childClosurePlan) {
	var runs []*archiveRun
	var plans []childClosurePlan
	shells := m.shellTools()
	for _, child := range children {
		id := child.ID
		sess, ok := m.sessionByID(id)
		if !ok || sess.Archived || !stillResting(sess, child) {
			continue
		}
		if retireHeld(m.sessions, id, shells) {
			continue
		}
		descendants := liveBelow(m.sessions, id)
		if m.cfg.Children.DryRun {
			ids := make([]string, 0, len(descendants))
			for _, descendant := range descendants {
				ids = append(ids, descendant.ID)
			}
			kind := "finished"
			if child.Hibernated {
				kind = "hibernated"
			}
			plans = append(plans, newChildClosurePlan(sess, kind, child.Via, ids))
			continue
		}
		run := m.newArchiveRun(append(descendants, sess), false, "", nil)
		run.reason = childSweepReason("finished and " + child.Via)
		run.sweep, run.recheckID, run.recheckAsleep = true, id, child.Hibernated
		runs = append(runs, run)
	}
	return runs, plans
}

// stillResting reports whether the row on the board is still the rest the
// sweep chose child for: finished or idle for a live child, and dead for a
// hibernated one, which has no agent left to read any other way. Anything
// else went back to work, or woke, after the sweep read it.
func stillResting(sess store.Session, child store.RetirableChild) bool {
	if child.Hibernated {
		return sess.Status == status.Dead
	}
	return sess.Status == status.Finished || sess.Status == status.Idle
}

// retireHeld reports whether a finished child must stay even though its
// spawner has taken the finish in: a session under it, at any depth, is
// still live. A finished one counts, since only the
// child can take that finish in and it will be retired on its own first. A
// terminal it opened goes with it, as it does under x, and so does a
// descendant whose pane has already exited.
func retireHeld(rows []store.Session, id string, shells map[string]bool) bool {
	for _, kid := range liveBelow(rows, id) {
		if !shells[kid.Tool] && kid.Status != status.Dead {
			return true
		}
	}
	return false
}

// nestedShells is the active terminals nested directly under id, and whether
// any of them still has a pane up.
func nestedShells(rows []store.Session, id string, shells map[string]bool, exists func(string) bool) ([]string, bool) {
	var ids []string
	for _, row := range rows {
		if row.ParentID != id || row.Archived || !shells[row.Tool] {
			continue
		}
		if exists(row.ID) {
			return nil, true
		}
		ids = append(ids, row.ID)
	}
	return ids, false
}

// liveBelow is every session under id, by who spawned it, still on the
// active list.
func liveBelow(rows []store.Session, id string) []store.Session {
	var out []store.Session
	for _, kid := range store.Descendants(rows, id) {
		if !kid.Archived {
			out = append(out, kid)
		}
	}
	return out
}

// shellTools is the configured tools that open a shell rather than an agent.
func (m *Model) shellTools() map[string]bool {
	shells := map[string]bool{}
	for name, tool := range m.cfg.Tools {
		if tool.Shell {
			shells[name] = true
		}
	}
	return shells
}

// childFinishedGrace is how long a finished child is kept once its spawner
// has taken the finish in, falling back to the built-in default for a model
// built without a config.
func (m *Model) childFinishedGrace() time.Duration {
	if d := m.cfg.Children.FinishedGrace.Duration; d > 0 {
		return d
	}
	return 10 * time.Minute
}

// childAutoArchiveAfter is the configured window, falling back to the
// built-in default for a model built without a config -- every test's.
func (m *Model) childAutoArchiveAfter() time.Duration {
	if d := m.cfg.Children.AutoArchiveAfter.Duration; d > 0 {
		return d
	}
	return 30 * time.Minute
}

// childSweepReason is how the archived view words an archive the child sweep
// made on its own, so a child that disappeared from the list says the board
// filed it and on which rule. keep on create_session, or [children]
// keep_finished for the whole board, stops it.
func childSweepReason(rule string) string {
	return "archived automatically by the child sweep: " + rule
}
