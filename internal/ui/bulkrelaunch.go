package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/store"
)

// A key that brings back more than one session starts them one at a time,
// each taking its turn in the relaunch queue every relaunch on the machine
// shares (see launchpace). Every launch runs the CLI's startup hooks, its MCP
// servers and a transcript read before it reaches its prompt, and launches a
// couple of seconds apart overlap until the host is saturated.
//
// The wait for each turn runs in a command, so the board stays live while
// the status line counts the run down, and esc on the list stops it. One
// failed launch leaves the rest to go. Bringing back a single session still
// goes at once, as it always has.

// bulkKind is what a bulk relaunch does for each of its sessions.
type bulkKind int

const (
	// bulkRevive brings a dead session back on the conversation it held.
	bulkRevive bulkKind = iota
	// bulkRestore is a revive that also files the row back out of the
	// archive.
	bulkRestore
	// bulkWake brings a hibernated session back on its conversation.
	bulkWake
)

func (k bulkKind) verb() string {
	return [...]string{"revive", "restore", "wake"}[k]
}

func (k bulkKind) doing() string {
	return [...]string{"reviving", "restoring", "waking"}[k]
}

func (k bulkKind) done() string {
	return [...]string{"revived", "restored", "woke"}[k]
}

// bulkRequest is a bulk relaunch before it starts, held by the confirm
// dialog while the board waits for the operator's answer.
type bulkRequest struct {
	kind bulkKind
	// sessions are the rows to launch, in order.
	sessions []store.Session
	// unarchive are live rows a restore files back out without a launch.
	unarchive []store.Session
	// skipped counts rows left out because they open a conversation picker,
	// which needs an answer typed in each pane.
	skipped int
	// where names the group the request covers, empty for the whole view.
	where string
	// emptyNotice is what the status line says when nothing needed it.
	emptyNotice string
}

// bulkRun is a bulk relaunch in progress. It is the only one: a second
// request while it runs says how far it has got.
type bulkRun struct {
	bulkRequest
	gen    int
	total  int
	queue  []store.Session
	ctx    context.Context
	cancel context.CancelFunc

	launched, filed, degraded, left int
	firstErr                        string
	notes                           []string
}

// bulkSlotMsg is the relaunch queue's answer for the run's next session.
type bulkSlotMsg struct {
	gen  int
	id   string
	slot launchpace.Slot
	err  error
}

// bulkRetryMsg asks again for a run held while the host was short of
// memory.
type bulkRetryMsg struct{ gen int }

// bulkMemoryRetry is how long a run held by memory pressure waits before it
// asks the queue again.
const bulkMemoryRetry = 10 * time.Second

// relaunchMany starts req, first asking the operator with a dialog that
// takes y and nothing else when ask is set and req would launch more than
// the configured number of sessions.
func (m *Model) relaunchMany(req bulkRequest, ask bool) tea.Cmd {
	if m.bulkBusy() {
		return nil
	}
	if ask && len(req.sessions) > m.cfg.Relaunch.ConfirmAboveOrDefault() {
		m.confirm = confirmTarget{
			action: actionBulk,
			bulk:   &req,
			onlyY:  true,
			label:  bulkConfirmLabel(req),
		}
		m.mode = modeConfirmDelete
		return nil
	}
	return m.startBulk(req)
}

func bulkConfirmLabel(req bulkRequest) string {
	n := len(req.sessions)
	what := fmt.Sprintf("%s %d sessions", req.kind.verb(), n)
	switch {
	case req.where != "":
		what += " in " + displayGroup(req.where)
	case req.kind == bulkWake:
		what = fmt.Sprintf("wake %d hibernated sessions", n)
	case req.kind == bulkRevive:
		what = fmt.Sprintf("revive %d dead sessions", n)
	}
	return what + "? they start one at a time, each once the last is at its prompt; esc on the list stops them."
}

// bulkBusy says how far the run in progress has got, when there is one:
// there is only ever one run.
func (m *Model) bulkBusy() bool {
	if m.bulk == nil {
		return false
	}
	m.errBar.text = "already " + m.bulkProgress()
	return true
}

// startBulk runs req: a single launch at once, more than one through the
// relaunch queue, one turn at a time.
func (m *Model) startBulk(req bulkRequest) tea.Cmd {
	if m.bulkBusy() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.bulkGen++
	run := &bulkRun{bulkRequest: req, gen: m.bulkGen, total: len(req.sessions), queue: req.sessions, ctx: ctx, cancel: cancel}
	m.bulk = run
	for _, sess := range req.unarchive {
		if err := m.queueWrite(func(st *store.Store) error { return st.SetArchived(sess.ID, false) }); err != nil {
			run.fail(err)
			continue
		}
		m.markRestoredLocally(sess.ID)
		run.filed++
	}
	if len(run.queue) == 1 {
		sess := run.queue[0]
		run.queue = nil
		m.bulkLaunch(run, sess, launchpace.Slot{}, false)
	}
	return m.bulkAsk()
}

// bulkAsk asks the relaunch queue for the run's next turn, in a command
// that waits until the queue lets it go. Rows that no longer need it go by
// without spending a turn; a run with nothing left is finished here.
func (m *Model) bulkAsk() tea.Cmd {
	run := m.bulk
	if run == nil {
		return nil
	}
	for len(run.queue) > 0 {
		if _, ok := m.bulkTarget(run, run.queue[0]); ok {
			break
		}
		run.queue = run.queue[1:]
	}
	if len(run.queue) == 0 {
		m.finishBulk()
		return nil
	}
	m.errBar.text = m.bulkProgress()
	pacer := m.relaunchPacer()
	gen, id, ctx := run.gen, run.queue[0].ID, run.ctx
	return func() tea.Msg {
		if pacer == nil {
			return bulkSlotMsg{gen: gen, id: id}
		}
		slot, err := pacer.Wait(ctx, id)
		return bulkSlotMsg{gen: gen, id: id, slot: slot, err: err}
	}
}

// stepBulk launches the session the queue just admitted and asks for the
// next. An answer for a run that has since stopped gives its turn back.
func (m *Model) stepBulk(msg bulkSlotMsg) tea.Cmd {
	run := m.bulk
	if run == nil || msg.gen != run.gen || len(run.queue) == 0 || run.queue[0].ID != msg.id {
		m.writePaceOffLoop(msg.slot.Cancel)
		return nil
	}
	if errors.Is(msg.err, launchpace.ErrMemoryPressure) {
		m.errBar.text = m.bulkProgress() + "; held while the host is short of memory"
		gen := run.gen
		return tea.Tick(bulkMemoryRetry, func(time.Time) tea.Msg { return bulkRetryMsg{gen: gen} })
	}
	if msg.err != nil {
		run.fail(msg.err)
		m.stopBulk()
		return nil
	}
	sess := run.queue[0]
	run.queue = run.queue[1:]
	m.bulkLaunch(run, sess, msg.slot, true)
	m.rebuildRows()
	m.requestRefresh()
	return m.bulkAsk()
}

// retryBulk asks again for a run that waited out memory pressure.
func (m *Model) retryBulk(msg bulkRetryMsg) tea.Cmd {
	if m.bulk == nil || m.bulk.gen != msg.gen {
		return nil
	}
	return m.bulkAsk()
}

// bulkTarget is snap's row as it stands now, and whether it still needs what
// the run is for. In the minutes a row can wait its turn the operator may
// have brought it back, archived or removed it, or mail may have woken it.
func (m *Model) bulkTarget(run *bulkRun, snap store.Session) (store.Session, bool) {
	sess, err := m.store.Get(snap.ID)
	if err != nil || m.tmux.Exists(snap.ID) || sess.Archived && !snap.Archived {
		return sess, false
	}
	if run.kind == bulkWake {
		hibernated, err := m.store.IsHibernated(snap.ID)
		return sess, err == nil && hibernated && !sess.Archived
	}
	return sess, true
}

// bulkLaunch brings back one session of run, with its turn in the queue
// already taken when paced. A row that no longer needs it gives the turn
// back.
func (m *Model) bulkLaunch(run *bulkRun, snap store.Session, slot launchpace.Slot, paced bool) {
	sess, ok := m.bulkTarget(run, snap)
	if !ok {
		if paced {
			m.writePaceOffLoop(slot.Cancel)
		}
		return
	}
	launch := func() error { return m.reviveSession(sess) }
	if run.kind == bulkWake {
		launch = func() error { return m.wakeHibernatedSession(sess) }
	}
	var err error
	if paced {
		err = m.launchInSlot(slot, sess.ID, launch)
	} else {
		err = launch()
	}
	if err != nil {
		run.fail(err)
		return
	}
	run.launched++
	if run.kind != bulkWake && m.degradedResumeNotice(sess) != "" {
		run.degraded++
	}
	if note := m.relaunchNotice(sess); note != "" {
		run.notes = append(run.notes, note)
	}
	if sess.Archived {
		// The relaunch filed the row back out in the store already, and a
		// second write would take it off its parent's done tally again.
		m.markRestoredLocally(sess.ID)
	}
}

func (r *bulkRun) fail(err error) {
	if r.firstErr == "" {
		r.firstErr = err.Error()
	}
}

// stopBulk stops the run in progress: the launch whose turn it is waiting on
// does not start, and the rest are left as they are.
func (m *Model) stopBulk() {
	run := m.bulk
	if run == nil {
		return
	}
	run.left = len(run.queue)
	run.queue = nil
	m.finishBulk()
}

// bulkProgress is the run's line on the status bar while it goes.
func (m *Model) bulkProgress() string {
	run := m.bulk
	at := min(run.total-len(run.queue)+1, run.total)
	return fmt.Sprintf("%s %d of %d, one at a time; esc stops", run.kind.doing(), at, run.total)
}

// finishBulk takes the run off the board and says what it did.
func (m *Model) finishBulk() {
	run := m.bulk
	m.bulk = nil
	run.cancel()
	done := run.launched + run.filed
	var text string
	switch {
	case done == 0 && run.skipped == 0 && run.left == 0 && run.firstErr == "":
		text = run.emptyNotice
	case run.firstErr != "" && run.degraded > 0:
		text = fmt.Sprintf("%s %d, %d without a captured id (used --continue), first error: %s", run.kind.done(), done, run.degraded, run.firstErr)
	case run.firstErr != "":
		text = fmt.Sprintf("%s %d, first error: %s", run.kind.done(), done, run.firstErr)
	case run.degraded > 0:
		text = fmt.Sprintf("%s %d, %d without a captured id (used --continue)", run.kind.done(), done, run.degraded)
	case run.skipped > 0 || run.left > 0:
		text = fmt.Sprintf("%s %d", run.kind.done(), done)
	}
	if run.left > 0 {
		text += fmt.Sprintf(", stopped with %d not started", run.left)
	}
	if run.skipped > 0 {
		text += ", " + individualResumeNotice(run.skipped)
	}
	text = joinNotices(text, strings.Join(run.notes, "; "))
	switch {
	case text != "":
		m.errBar.text = text
	case run.kind == bulkRevive:
		m.errBar.text = ""
	case run.kind == bulkWake:
		m.reportDone(fmt.Sprintf("woke %d from hibernation", done))
	default:
		m.reportDone(fmt.Sprintf("restored %d", done))
	}
	m.rebuildRows()
	m.requestRefresh()
}

// restoreConfirmedPaced answers a restore dialog that brings back more than
// one dead session: the group and the rows still running come out of the
// archive now, and the dead ones come back one at a time.
func (m *Model) restoreConfirmedPaced(dead []store.Session) tea.Cmd {
	if m.bulkBusy() {
		return nil
	}
	req := bulkRequest{kind: bulkRestore, sessions: dead}
	if m.confirm.isGroup {
		if err := m.store.SetGroupArchived(m.confirm.path, false); err != nil {
			m.errBar.text = err.Error()
			return nil
		}
		m.markGroupRestoredLocally(m.confirm.path)
	} else {
		req.unarchive = withoutSessions(m.confirm.sessions, dead)
	}
	return m.startBulk(req)
}
