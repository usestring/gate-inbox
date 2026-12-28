package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A key that brings back more than one session starts them through the
// relaunch queue every relaunch on the machine shares (see launchpace), each
// taking its turn. Every launch runs the CLI's startup hooks, its MCP servers
// and a transcript read before it reaches its prompt, and launches a couple
// of seconds apart overlap until the host is saturated. The queue lets
// several go at once, a second apart, while the host's CPUs are mostly idle,
// and one at a time otherwise.
//
// The wait for each turn runs in a command, so the board stays live while
// the status line counts down to the next launch and says what it waits on.
// Rows still waiting say so, with their place in the queue. A second request
// while one runs joins it rather than being dropped, and esc on the list
// twice in a row stops it: a single stray esc only says how to. One failed
// launch leaves the rest to go, and the end of the run names each failure.
// Bringing back a single session still goes at once, as it always has.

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

// bulkItem is one session waiting in a run, with what to do for it: a run
// that others joined can hold revives, restores and wakes together.
type bulkItem struct {
	sess store.Session
	kind bulkKind
}

// bulkFailure is a launch that did not happen, by the row's name.
type bulkFailure struct {
	name string
	err  string
}

// bulkRun is the bulk relaunch in progress. There is only ever one: a
// request made while it runs joins its queue.
type bulkRun struct {
	kind        bulkKind
	mixed       bool
	emptyNotice string
	gen         int
	total       int
	queue       []bulkItem
	ctx         context.Context
	cancel      context.CancelFunc

	// hold is why the queue has not admitted the next launch, as of its
	// last look, written by the command waiting on it; nil while it has
	// not looked yet.
	hold atomic.Pointer[launchpace.Hold]
	// escAt is when esc on the list was last pressed; a second within
	// bulkEscWindow stops the run.
	escAt time.Time
	// joined says how a request that joined the run changed it, until
	// bulkJoinNoteFor after joinedAt.
	joined   string
	joinedAt time.Time

	launched, filed, degraded, left, skipped int
	failures                                 []bulkFailure
	notes                                    []string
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

// bulkTickMsg repaints the run's countdown.
type bulkTickMsg struct{ gen int }

const (
	// bulkMemoryRetry is how long a run held by memory pressure waits
	// before it asks the queue again.
	bulkMemoryRetry = 10 * time.Second
	// bulkEscWindow is how soon a second esc must follow the first to stop
	// the run.
	bulkEscWindow = 3 * time.Second
	// bulkJoinNoteFor is how long the status line says what a join added.
	bulkJoinNoteFor = 6 * time.Second
	// bulkFailuresNamed is how many failures the end of a run names.
	bulkFailuresNamed = 3
)

// relaunchMany starts req, first asking the operator with a dialog that
// takes y and nothing else when ask is set and req would launch more than
// the configured number of sessions. With a run in progress, req joins it.
func (m *Model) relaunchMany(req bulkRequest, ask bool) tea.Cmd {
	if ask && len(req.sessions) > m.cfg.Relaunch.ConfirmAboveOrDefault() {
		m.confirm = confirmTarget{
			action: actionBulk,
			bulk:   &req,
			onlyY:  true,
			label:  m.bulkConfirmLabel(req),
		}
		m.mode = modeConfirmDelete
		return nil
	}
	return m.startBulk(req)
}

func (m *Model) bulkConfirmLabel(req bulkRequest) string {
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
	how := "they start in turn: several at once while the host is idle, one at a time while it is busy; esc twice on the list stops them."
	if m.bulk != nil {
		how = "they join the relaunch already running, after its " + fmt.Sprint(len(m.bulk.queue)) + " waiting; esc twice on the list stops them all."
	}
	return what + "? " + how
}

// startBulk runs req: a single launch at once, more than one through the
// relaunch queue. With a run in progress, req joins it.
func (m *Model) startBulk(req bulkRequest) tea.Cmd {
	if m.bulk != nil {
		m.joinBulk(req)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.bulkGen++
	run := &bulkRun{kind: req.kind, emptyNotice: req.emptyNotice, skipped: req.skipped, gen: m.bulkGen, ctx: ctx, cancel: cancel}
	m.bulk = run
	m.bulkUnarchive(run, req.unarchive)
	run.add(req.kind, req.sessions)
	if len(run.queue) == 1 {
		item := run.queue[0]
		run.queue = nil
		m.bulkLaunch(run, item, launchpace.Slot{}, false)
	}
	m.startBulkTicker(run)
	return m.bulkAsk()
}

// joinBulk adds req to the run in progress: its sessions go to the back of
// the queue, less any already in it, and its rows still running come out of
// the archive now. The run's own wait carries on and reaches them in turn.
func (m *Model) joinBulk(req bulkRequest) {
	run := m.bulk
	filed := run.filed
	m.bulkUnarchive(run, req.unarchive)
	run.skipped += req.skipped
	added := run.add(req.kind, req.sessions)
	if added > 0 && req.kind != run.kind {
		run.mixed = true
	}
	var parts []string
	switch {
	case added > 0:
		parts = append(parts, fmt.Sprintf("queued %d more", added))
	case len(req.sessions) > 0:
		parts = append(parts, "already queued")
	}
	if n := run.filed - filed; n > 0 {
		parts = append(parts, fmt.Sprintf("restored %d running", n))
	}
	if req.skipped > 0 {
		parts = append(parts, individualResumeNotice(req.skipped))
	}
	if len(parts) == 0 {
		parts = append(parts, req.emptyNotice)
	}
	run.joined, run.joinedAt = strings.Join(parts, ", "), m.now()
	m.rebuildRows()
}

// add queues sessions for kind, leaving out any the run already holds, and
// says how many it added. A restore that reaches a row archived since it was
// queued takes the row's place over, since only its snapshot says to bring
// the row back out of the archive.
func (r *bulkRun) add(kind bulkKind, sessions []store.Session) int {
	added := 0
	for _, sess := range sessions {
		if i := r.position(sess.ID); i > 0 {
			if queued := &r.queue[i-1]; kind == bulkRestore && sess.Archived && !queued.sess.Archived {
				*queued = bulkItem{sess: sess, kind: kind}
				r.mixed = r.mixed || kind != r.kind
			}
			continue
		}
		r.queue = append(r.queue, bulkItem{sess: sess, kind: kind})
		r.total++
		added++
	}
	return added
}

// position is id's place in the queue from 1, or 0 when it is not in it.
func (r *bulkRun) position(id string) int {
	for i, item := range r.queue {
		if item.sess.ID == id {
			return i + 1
		}
	}
	return 0
}

// bulkUnarchive files running rows back out of the archive for a restore.
func (m *Model) bulkUnarchive(run *bulkRun, sessions []store.Session) {
	for _, sess := range sessions {
		if err := m.queueWrite(func(st *store.Store) error { return st.SetArchived(sess.ID, false) }); err != nil {
			run.fail(sess, err)
			continue
		}
		m.markRestoredLocally(sess.ID)
		run.filed++
	}
}

// startBulkTicker repaints the run's countdown once a second until it ends.
// A board without a way to post messages (tests) paints on its own messages.
func (m *Model) startBulkTicker(run *bulkRun) {
	if m.post == nil {
		return
	}
	post, gen, ctx := m.post, run.gen, run.ctx
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				post(bulkTickMsg{gen: gen})
			}
		}
	}()
}

// bulkTicked answers a countdown tick: only the status card reads the
// clock, so the rail keeps its memo.
func (m *Model) bulkTicked(msg bulkTickMsg) {
	if m.bulk != nil && m.bulk.gen == msg.gen {
		m.keepRail()
	}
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
		if _, ok := m.bulkTarget(run.queue[0]); ok {
			break
		}
		run.queue = run.queue[1:]
	}
	if len(run.queue) == 0 {
		m.finishBulk()
		return nil
	}
	pacer := m.relaunchPacer()
	gen, id, ctx := run.gen, run.queue[0].sess.ID, run.ctx
	return func() tea.Msg {
		if pacer == nil {
			return bulkSlotMsg{gen: gen, id: id}
		}
		slot, err := pacer.WaitWatch(ctx, id, func(hold launchpace.Hold) { run.hold.Store(&hold) })
		return bulkSlotMsg{gen: gen, id: id, slot: slot, err: err}
	}
}

// stepBulk launches the session the queue just admitted and asks for the
// next. An answer for a run that has since stopped gives its turn back.
func (m *Model) stepBulk(msg bulkSlotMsg) tea.Cmd {
	run := m.bulk
	if run == nil || msg.gen != run.gen || len(run.queue) == 0 || run.queue[0].sess.ID != msg.id {
		m.writePaceOffLoop(msg.slot.Cancel)
		return nil
	}
	if errors.Is(msg.err, launchpace.ErrMemoryPressure) {
		run.hold.Store(&launchpace.Hold{Reason: bulkHoldMemory, Until: m.now().Add(bulkMemoryRetry)})
		gen := run.gen
		return tea.Tick(bulkMemoryRetry, func(time.Time) tea.Msg { return bulkRetryMsg{gen: gen} })
	}
	if msg.err != nil {
		run.fail(store.Session{}, msg.err)
		m.stopBulk()
		return nil
	}
	run.hold.Store(nil)
	item := run.queue[0]
	run.queue = run.queue[1:]
	m.bulkLaunch(run, item, msg.slot, true)
	m.rebuildRows()
	m.requestRefresh()
	return m.bulkAsk()
}

// bulkHoldMemory is the hold the board puts up itself while the memory
// guard refuses the run's launches; the queue never reports it.
const bulkHoldMemory = launchpace.HoldReason(-1)

// retryBulk asks again for a run that waited out memory pressure.
func (m *Model) retryBulk(msg bulkRetryMsg) tea.Cmd {
	if m.bulk == nil || m.bulk.gen != msg.gen {
		return nil
	}
	return m.bulkAsk()
}

// bulkTarget is item's row as it stands now, and whether it still needs
// what it was queued for. In the minutes a row can wait its turn the
// operator may have brought it back, archived or removed it, or mail may
// have woken it.
func (m *Model) bulkTarget(item bulkItem) (store.Session, bool) {
	snap := item.sess
	sess, err := m.store.Get(snap.ID)
	if err != nil || m.tmux.Exists(snap.ID) || sess.Archived && !snap.Archived {
		return sess, false
	}
	if item.kind == bulkWake {
		hibernated, err := m.store.IsHibernated(snap.ID)
		return sess, err == nil && hibernated && !sess.Archived
	}
	return sess, true
}

// bulkLaunch brings back one session of run, with its turn in the queue
// already taken when paced. A row that no longer needs it gives the turn
// back.
func (m *Model) bulkLaunch(run *bulkRun, item bulkItem, slot launchpace.Slot, paced bool) {
	sess, ok := m.bulkTarget(item)
	if !ok {
		if paced {
			m.writePaceOffLoop(slot.Cancel)
		}
		return
	}
	launch := func() error { return m.reviveSession(sess) }
	if item.kind == bulkWake {
		launch = func() error { return m.wakeHibernatedSession(sess) }
	}
	var err error
	if paced {
		err = m.launchInSlot(slot, sess.ID, launch)
	} else {
		err = launch()
	}
	if err != nil {
		run.fail(sess, err)
		return
	}
	run.launched++
	if item.kind != bulkWake && m.degradedResumeNotice(sess) != "" {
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

func (r *bulkRun) fail(sess store.Session, err error) {
	r.failures = append(r.failures, bulkFailure{name: sess.Name, err: err.Error()})
}

// escBulk answers esc on the list while a run goes: the first says how to
// stop it, and a second within bulkEscWindow stops it.
func (m *Model) escBulk() {
	run := m.bulk
	now := m.now()
	if !run.escAt.IsZero() && !now.Before(run.escAt) && now.Sub(run.escAt) <= bulkEscWindow {
		m.stopBulk()
		return
	}
	run.escAt = now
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
	m.rebuildRows()
}

func (r *bulkRun) doing() string {
	if r.mixed {
		return "relaunching"
	}
	return r.kind.doing()
}

func (r *bulkRun) done() string {
	if r.mixed {
		return "brought back"
	}
	return r.kind.done()
}

// bulkLine is the run's line on the status card while it goes: how far it
// has got, what the next launch waits on and for how long, and how to stop
// it. It sits above any other status message rather than being one, so a
// notice from elsewhere does not hide it.
func (m *Model) bulkLine() string {
	run := m.bulk
	if run == nil {
		return ""
	}
	now := m.now()
	at := min(run.total-len(run.queue)+1, run.total)
	parts := []string{fmt.Sprintf("%s %d of %d", run.doing(), at, run.total), run.waitText(now)}
	if run.joined != "" && !now.Before(run.joinedAt) && now.Sub(run.joinedAt) < bulkJoinNoteFor {
		parts = append(parts, run.joined)
	}
	if n := len(run.failures); n > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", n))
	}
	if !run.escAt.IsZero() && !now.Before(run.escAt) && now.Sub(run.escAt) <= bulkEscWindow {
		parts = append(parts, fmt.Sprintf("esc again to stop the %d left", len(run.queue)))
	} else {
		parts = append(parts, "esc twice stops")
	}
	return keyStyle.Render("↻ ") + subtleStyle.Render(strings.Join(parts, " · "))
}

// waitText is what the next launch is waiting on.
func (r *bulkRun) waitText(now time.Time) string {
	hold := r.hold.Load()
	if hold == nil {
		return "next starting"
	}
	left := hold.Until.Sub(now)
	var text string
	switch hold.Reason {
	case bulkHoldMemory:
		return "held: host short of memory, retry in " + bulkCountdown(left)
	case launchpace.HoldStarting:
		if hold.InFlight == 1 {
			text = "next when the launch starting reaches its prompt, at most " + bulkCountdown(left)
		} else {
			text = fmt.Sprintf("next when one of %d starting reaches its prompt, at most %s", hold.InFlight, bulkCountdown(left))
		}
	case launchpace.HoldAhead:
		text = "next after a launch that goes first"
	case launchpace.HoldBusy:
		text = "next in " + bulkCountdown(left) + ", host busy"
		switch {
		case hold.Room.Memory:
			text += " (memory pressure)"
		case hold.Room.Known:
			text += fmt.Sprintf(" (CPU %d%%)", int(math.Round(hold.Room.Busy*100)))
		default:
			text += " (load high)"
		}
	default:
		text = "next in " + bulkCountdown(left)
	}
	if hold.Limit > 1 {
		text += fmt.Sprintf(", up to %d at once", hold.Limit)
	}
	return text
}

// bulkCountdown is d to the next whole second, as the status card counts it.
func bulkCountdown(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	switch {
	case secs <= 0:
		return "a moment"
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	default:
		return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
	}
}

// bulkQueuedLabel is a row's label while it waits in the run: its place in
// the queue, so a dead row that is about to come back does not read as one
// nobody is doing anything about.
func (m *Model) bulkQueuedLabel(id string) string {
	if m.bulk == nil {
		return ""
	}
	switch pos := m.bulk.position(id); pos {
	case 0:
		return ""
	case 1:
		return statusTint(status.Starting, "queued, next")
	default:
		return statusTint(status.Starting, fmt.Sprintf("queued #%d", pos))
	}
}

// finishBulk takes the run off the board and says what it did, naming each
// launch that failed.
func (m *Model) finishBulk() {
	run := m.bulk
	m.bulk = nil
	run.cancel()
	done := run.launched + run.filed
	if done == 0 && run.skipped == 0 && run.left == 0 && len(run.failures) == 0 {
		m.errBar.text = run.emptyNotice
		return
	}
	text := fmt.Sprintf("%s %d", run.done(), done)
	if run.degraded > 0 {
		text += fmt.Sprintf(", %d without a captured id (used --continue)", run.degraded)
	}
	if n := len(run.failures); n > 0 {
		named := make([]string, 0, bulkFailuresNamed)
		for _, f := range run.failures[:min(n, bulkFailuresNamed)] {
			if f.name == "" {
				named = append(named, f.err)
				continue
			}
			named = append(named, f.name+" ("+f.err+")")
		}
		text += fmt.Sprintf(", %d failed: %s", n, strings.Join(named, ", "))
		if n > bulkFailuresNamed {
			text += fmt.Sprintf(" and %d more", n-bulkFailuresNamed)
		}
	}
	if run.left > 0 {
		text += fmt.Sprintf(", stopped with %d not started", run.left)
	}
	if run.skipped > 0 {
		text += ", " + individualResumeNotice(run.skipped)
	}
	text = joinNotices(text, strings.Join(run.notes, "; "))
	if len(run.failures) > 0 || run.left > 0 || run.skipped > 0 || run.degraded > 0 || len(run.notes) > 0 {
		m.errBar.text = text
	} else {
		m.reportDone(text)
	}
	m.rebuildRows()
	m.requestRefresh()
}

// restoreConfirmedPaced answers a restore dialog that brings back more than
// one dead session: the group and the rows still running come out of the
// archive now, and the dead ones come back in turn, joining a run already
// going.
func (m *Model) restoreConfirmedPaced(dead []store.Session) tea.Cmd {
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
