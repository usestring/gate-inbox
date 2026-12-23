package ui

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// triageWarmAhead is how many of the drain's next handoffs the warm pass
// looks at: the sessions the operator is about to be shown, so each costs no
// launch when its turn comes. Warming further down starts agents the
// operator may not reach for hours, each a full CLI start and then an idle
// agent's memory: a drain that walked its whole queue woke 95 sleepers in
// seven minutes on 2026-12-07 and saturated a 16-core host.
const triageWarmAhead = 4

// triageWarmMsg is the relaunch queue's answer for the sleeper id: a turn
// taken, or err when the queue is busy or the host is short of memory, with
// wait how long the queue says the next look should be put off.
type triageWarmMsg struct {
	id   string
	slot launchpace.Slot
	wait time.Duration
	err  error
}

// triageWarmRetryMsg is the look a refused or landed warm scheduled for when
// the queue said its next turn could come.
type triageWarmRetryMsg struct{}

// A warm the queue refused looks again once the queue says its turn can
// come, within these bounds. The poll pass looks on its own cadence as well,
// so the upper bound only caps how long a hint is trusted.
const (
	triageWarmRetryMin = 250 * time.Millisecond
	triageWarmRetryMax = 30 * time.Second
)

// The two reasons a look holds a warm back for memory: the board's own warm
// ceiling, and macOS reporting memory pressure to the relaunch queue. Both
// are right to stop it; they only have to be visible (memoryPaused).
const (
	triageWarmCeiling  = "memory use is at the warm ceiling"
	triageWarmPressure = "macOS reports memory pressure"
)

type triageWarm struct {
	launched map[string]triageWarmLaunch
	failed   map[string]bool
	// asking is held while a look at the relaunch queue runs, so looks that
	// pile up behind a lock another process holds are dropped rather than
	// queued. The command takes it, never the loop: a command dropped unrun
	// must not hold it.
	asking *atomic.Bool
	// retryArmed is set while a scheduled look is pending, so a pass only
	// ever has one of its own waiting on the queue.
	retryArmed bool
	// skipped is why the last look started nothing, logged once each time it
	// changes rather than on every poll pass.
	skipped string
	// memoryPaused is set while the last look found a sleeper to warm and
	// memory held it back, so the board can say warming is paused rather
	// than leave the handoffs ahead to start cold without a word.
	memoryPaused bool
	// pending is the warms whose launch is running off the loop, each with
	// what a key asked for on its row meanwhile (wakeForFocus): the drain can
	// reach a sleeper before its warm's pane is up, and the landing then
	// enters it as landRelaunch does for a key's own wake.
	pending map[string]relaunchThen

	sensitivity string
}

type triageWarmLaunch struct {
	launchedAt   time.Time
	lastStatusAt time.Time
}

// triageWarmCandidate is the hibernated session to start so the handoffs
// ahead cost no launch, or why the pass may not start one.
func (m *Model) triageWarmCandidate() (store.Session, string) {
	if !m.triage {
		return store.Session{}, "triage is off"
	}
	if m.bulk != nil {
		return store.Session{}, "a bulk relaunch is running"
	}
	if len(m.hibernated) == 0 {
		return store.Session{}, "no session is hibernated"
	}
	sess, reason := m.triageWarmPick(m.triageDrainFrom())
	if reason != "" {
		return sess, reason
	}
	// The window bounds how many start, and the sweep holds the window, so
	// memory only has to be clear of the warm ceiling, not the sweep's line.
	// Checked once there is a sleeper to warm, so a window already awake is
	// not reported as paused.
	if !sessioncmd.HibernateWarmAllowed(m.triageWarm.sensitivity, m.snap) {
		return store.Session{}, triageWarmCeiling
	}
	return sess, ""
}

// triageDrainFrom is where the drain's next handoffs are counted from: the
// session the operator is in, or the head of the queue when they are in
// none (on the list, the Reviews page, or a picker opened over a pane). The
// warm pass and the sweep's hold both walk from here, so the sweep holds
// exactly the window the warm pass fills. They once walked from different
// places, and warming stopped altogether outside a pane or the Reviews page
// while the sweep still held a window.
func (m *Model) triageDrainFrom() string {
	if sess, ok := m.inSession(); ok {
		return sess.ID
	}
	return ""
}

// triageWarmPick is the sleeper to start among the drain's next
// triageWarmAhead handoffs after leftID, walked in the order the drain will
// hand them over. Raised work in that window goes first; a low tier starts
// only once nothing above it there is still asleep.
//
// A session triage warmed that the sweep put back to sleep while it was
// out of the window (work that arrived ahead pushed it out) is started
// again like any other sleeper there. The sweep holds the whole window and
// will not stop a session within five minutes of its relaunch, so the two
// cannot take turns stopping and starting it. Waking it only as the next
// handoff left the rest of the window cold.
func (m *Model) triageWarmPick(leftID string) (store.Session, string) {
	var low store.Session
	lowFound := false
	ahead := m.triageAhead(leftID)
	if len(ahead) == 0 {
		return store.Session{}, "the drain has no next handoff"
	}
	var awake, failed, headed int
	for _, index := range ahead {
		sess := m.rows[index].sess
		switch {
		case m.shownStatus(sess) != status.Hibernating || m.relaunching[sess.ID]:
			// A sleeper whose launch is under way off the loop counts as
			// awake: asking again would only take a second turn for it.
			awake++
			continue
		case m.triageWarm.failed[sess.ID]:
			failed++
			continue
		case m.triageHasHeadPane(index):
			headed++
			continue
		}
		if !m.tierOf(sess).Deferred() {
			return sess, ""
		}
		if !lowFound {
			low, lowFound = sess, true
		}
	}
	if lowFound {
		return low, ""
	}
	return store.Session{}, fmt.Sprintf("none of the next %d handoffs is asleep (%d awake, %d failed to start, %d under a header page)",
		len(ahead), awake, failed, headed)
}

// triageAhead is the rows of the drain's next triageWarmAhead handoffs after
// leftID, in the order the drain will hand them over. The Reviews tab can
// take one of those turns, but it is no row and has nothing to warm.
func (m *Model) triageAhead(leftID string) []int {
	tried := make(map[string]bool, triageWarmAhead)
	ahead := make([]int, 0, triageWarmAhead)
	for range triageWarmAhead {
		index, ok := m.nextTriageInput(leftID, tried)
		if !ok {
			break
		}
		if index == reviewsTurn {
			tried[reviewsTriedKey] = true
			continue
		}
		tried[m.rows[index].sess.ID] = true
		ahead = append(ahead, index)
	}
	return ahead
}

// triageSweepHold is the sessions the hibernate sweep must leave running so
// the drain's next handoffs are still up when the operator reaches them: the
// window the warm pass fills, walked from the same place. Nil outside triage.
func (m *Model) triageSweepHold() []string {
	if !m.triage {
		return nil
	}
	ahead := m.triageAhead(m.triageDrainFrom())
	hold := make([]string, 0, len(ahead))
	for _, index := range ahead {
		hold = append(hold, m.rows[index].sess.ID)
	}
	return hold
}

// noteTriageWarmSkip logs why a look started nothing, once per change of
// reason; an empty reason is a warm started, which re-arms the log.
func (m *Model) noteTriageWarmSkip(reason string, args ...any) {
	paused := reason == triageWarmCeiling || reason == triageWarmPressure
	if paused != m.triageWarm.memoryPaused {
		m.triageWarm.memoryPaused = paused
		if paused {
			logging.Info("triage warming paused: the host is short of memory", append([]any{"reason", reason}, args...)...)
		} else {
			logging.Info("triage warming resumed")
		}
	}
	if reason == m.triageWarm.skipped {
		return
	}
	m.triageWarm.skipped = reason
	if reason == "" {
		return
	}
	logging.Debug("triage warm skipped", append([]any{"reason", reason}, args...)...)
}

func (m *Model) triageHasHeadPane(index int) bool {
	for i := index - 1; i >= 0 && m.rows[i].isHead() && m.rows[i].sess.ID == m.rows[index].sess.ID; i-- {
		if m.headPaneOf(m.rows[i].head) != nil {
			return true
		}
	}
	return false
}

// triageWarmCmd asks the relaunch queue for the next sleeper's turn, off the
// event loop. A warm is speculative, so it never waits in line: a busy queue
// answers with when to look again (see warmNextTriageSession), and a short
// host passes the look by until the next poll pass.
func (m *Model) triageWarmCmd() tea.Cmd {
	sess, reason := m.triageWarmCandidate()
	if reason != "" {
		m.noteTriageWarmSkip(reason)
		return nil
	}
	pacer := m.relaunchPacer()
	if pacer == nil {
		m.noteTriageWarmSkip("no relaunch queue")
		return nil
	}
	if m.triageWarm.asking == nil {
		m.triageWarm.asking = new(atomic.Bool)
	}
	asking, id := m.triageWarm.asking, sess.ID
	return func() tea.Msg {
		if !asking.CompareAndSwap(false, true) {
			return nil
		}
		defer asking.Store(false)
		slot, wait, err := pacer.TryWarm(id, triageWarmAhead)
		return triageWarmMsg{id: id, slot: slot, wait: wait, err: err}
	}
}

// warmNextTriageSession starts the sleeper the queue gave a turn, and asks
// for the next look. The window refills at the queue's own pace rather than
// one start per poll pass: a start looks again at once, and a busy queue is
// asked again when it says the turn can come. Memory pressure waits for the
// poll pass, as it always has.
func (m *Model) warmNextTriageSession(msg triageWarmMsg) tea.Cmd {
	if msg.err != nil {
		switch {
		case errors.Is(msg.err, launchpace.ErrBusy):
			m.noteTriageWarmSkip("the relaunch queue is busy", "session", msg.id, "wait", msg.wait.Round(time.Millisecond).String())
			return m.triageWarmRetry(msg.wait)
		case errors.Is(msg.err, launchpace.ErrMemoryPressure):
			m.noteTriageWarmSkip(triageWarmPressure, "session", msg.id)
		default:
			m.noteTriageWarmSkip("the relaunch queue refused the warm", "session", msg.id, logging.Err(msg.err))
		}
		return nil
	}
	// The handoff can run before this message. Recheck the queue so the
	// detached launch still follows the operator's current queue; a turn
	// taken for a sleeper that is no longer next goes back, and the one that
	// is next is asked for.
	sess, reason := m.triageWarmCandidate()
	if reason != "" || sess.ID != msg.id || !m.isHibernated(sess) {
		m.writePaceOffLoop(msg.slot.Cancel)
		if reason == "" {
			reason = "the window moved before the queue's turn came"
		}
		m.noteTriageWarmSkip(reason, "session", msg.id)
		return m.triageWarmRetry(0)
	}
	// The launch itself (a tmux window, the store's writes) runs in the
	// returned command, as a key's wake does: run on the loop it held the
	// board for a second or more per warm. landTriageWarm takes it back.
	var launch tea.Cmd
	if err := m.launchInSlot(msg.slot, sess.ID, func() error {
		var err error
		launch, err = m.relaunchRunOffLoop(relaunchRun{sess: sess, wake: true, warm: true, slot: msg.slot})
		return err
	}); err != nil {
		return m.triageWarmFailed(sess.ID, err)
	}
	if m.triageWarm.pending == nil {
		m.triageWarm.pending = make(map[string]relaunchThen, triageWarmAhead)
	}
	m.triageWarm.pending[sess.ID] = relaunchThenNothing
	m.noteTriageWarmSkip("")
	logging.Debug("triage warm started", "session", sess.ID)
	return launch
}

// landTriageWarm is a warm's launch back on the loop. It enters the woken
// row as landRelaunch does, without the notice or focus a key's wake gets,
// and looks for the next sleeper at once. The warm's turn in the queue was
// taken before the launch, so it is not entered again; a launch that
// started no pane of its own gives the turn back (Cancel removes only this
// turn, so a pane another key brought up meanwhile keeps its own). A key
// that asked to enter the row while the launch ran (pending) has its step
// taken here, if the operator is still on the row.
func (m *Model) landTriageWarm(msg relaunchedMsg) tea.Cmd {
	r := msg.run
	id := r.sess.ID
	then := m.triageWarm.pending[id]
	delete(m.triageWarm.pending, id)
	if !r.landed {
		if msg.launchedAt.IsZero() {
			m.writePaceOffLoop(r.slot.Cancel)
		} else {
			if msg.err == nil {
				m.hibernated = slices.DeleteFunc(slices.Clone(m.hibernated), func(h string) bool { return h == id })
			}
			m.bindReviveLocally(id, msg.launchedAt)
		}
	}
	if msg.err != nil {
		m.rebuildRows()
		if then != relaunchThenNothing {
			// The operator is waiting on this row, so the failure is theirs
			// to see, as a key's own wake reports it.
			m.reportLaunchError(msg.err)
		}
		return m.triageWarmFailed(id, msg.err)
	}
	if m.triageWarm.launched == nil {
		m.triageWarm.launched = make(map[string]triageWarmLaunch, triageWarmAhead)
	}
	m.triageWarm.launched[id] = triageWarmLaunch{launchedAt: time.Now(), lastStatusAt: r.sess.LastStatusAt}
	m.rebuildRows()
	m.requestRefresh()
	if then != relaunchThenNothing {
		m.reportDone("woke " + m.displayName(r.sess) + " from hibernation on its conversation")
		return tea.Batch(m.enterWokenRow(id, then), m.triageWarmCmd())
	}
	return m.triageWarmCmd()
}

// triageWarmFailed leaves id out of later looks until it changes, and looks
// for the next sleeper.
func (m *Model) triageWarmFailed(id string, err error) tea.Cmd {
	if m.triageWarm.failed == nil {
		m.triageWarm.failed = make(map[string]bool)
	}
	m.triageWarm.failed[id] = true
	logging.Warn("could not warm the next triage session", "session", id, logging.Err(err))
	return m.triageWarmRetry(0)
}

// triageWarmRetry schedules the next look after wait, clamped to
// [triageWarmRetryMin, triageWarmRetryMax], unless one is already pending.
func (m *Model) triageWarmRetry(wait time.Duration) tea.Cmd {
	if m.triageWarm.retryArmed || !m.triage {
		return nil
	}
	m.triageWarm.retryArmed = true
	wait = min(max(wait, triageWarmRetryMin), triageWarmRetryMax)
	return tea.Tick(wait, func(time.Time) tea.Msg { return triageWarmRetryMsg{} })
}

func (m *Model) isTriageWarmRest(sess store.Session) bool {
	// Keep a warm session in its old place until the operator reaches it.
	// A real question or turn from incoming mail still uses its live status.
	_, warmed := m.triageWarm.launched[sess.ID]
	return m.triage && warmed &&
		(sess.Status == status.Starting || sess.Status == status.Idle)
}

func (m *Model) reconcileTriageWarm(listedAt time.Time) {
	for id, launch := range m.triageWarm.launched {
		sess, ok := m.sessionByID(id)
		if listedAt.After(launch.launchedAt) && (!ok || sess.Archived || (sess.Status != status.Starting && sess.Status != status.Idle)) {
			delete(m.triageWarm.launched, id)
		}
	}
	for id := range m.triageWarm.failed {
		if sess, ok := m.sessionByID(id); !ok || m.shownStatus(sess) != status.Hibernating {
			delete(m.triageWarm.failed, id)
		}
	}
}
