package ui

import (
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
// taken, or err when the queue is busy or the host is short of memory.
type triageWarmMsg struct {
	id   string
	slot launchpace.Slot
	err  error
}

type triageWarm struct {
	launched map[string]triageWarmLaunch
	failed   map[string]bool
	// warmed is every session this drain has warmed and the operator has not
	// reached yet. One the hibernate sweep put back to sleep in the meantime
	// is woken again only once it is the next handoff (see triageWarmPick).
	warmed map[string]bool
	// asking is held while a look at the relaunch queue runs, so looks that
	// pile up behind a lock another process holds are dropped rather than
	// queued. The command takes it, never the loop: a command dropped unrun
	// must not hold it.
	asking *atomic.Bool

	sensitivity string
}

type triageWarmLaunch struct {
	launchedAt   time.Time
	lastStatusAt time.Time
}

// triageWarmCandidate is the hibernated session to start so the handoffs
// ahead cost no launch, or false when the pass may not start another.
func (m *Model) triageWarmCandidate() (store.Session, bool) {
	if !m.triage {
		m.triageWarm.warmed = nil
		return store.Session{}, false
	}
	if m.bulk != nil || len(m.hibernated) == 0 {
		return store.Session{}, false
	}
	// The window bounds how many start, and the sweep holds the window, so
	// memory only has to be clear of the warm ceiling, not the sweep's line.
	if !sessioncmd.HibernateWarmAllowed(m.triageWarm.sensitivity, m.snap) {
		return store.Session{}, false
	}
	var leftID string
	if m.ringed() {
		if sess, ok := m.selected(); ok {
			leftID = sess.ID
			delete(m.triageWarm.warmed, leftID)
		}
	} else if !m.reviewPageOpen() {
		return store.Session{}, false
	}
	return m.triageWarmPick(leftID)
}

// triageWarmPick is the sleeper to start among the drain's next
// triageWarmAhead handoffs after leftID, walked in the order the drain will
// hand them over. Raised work in that window goes first; a low tier starts
// only once nothing above it there is still asleep.
//
// A warmed session asleep again was stopped by the sweep while work that
// arrived ahead of it had pushed it out of the window, and leaving it for
// the operator to wake landed them on its cold start. It starts again only
// as the next handoff: the sweep holds that one, so the two cannot take
// turns stopping and starting it.
func (m *Model) triageWarmPick(leftID string) (store.Session, bool) {
	var low store.Session
	lowFound := false
	for i, index := range m.triageAhead(leftID) {
		sess := m.rows[index].sess
		if m.triageWarm.failed[sess.ID] || m.triageWarm.warmed[sess.ID] && i > 0 ||
			m.shownStatus(sess) != status.Hibernating || m.triageHasHeadPane(index) {
			continue
		}
		if !m.tierOf(sess).Deferred() {
			return sess, true
		}
		if !lowFound {
			low, lowFound = sess, true
		}
	}
	return low, lowFound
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
	var leftID string
	if sess, ok := m.inSession(); ok {
		leftID = sess.ID
	}
	ahead := m.triageAhead(leftID)
	hold := make([]string, 0, len(ahead))
	for _, index := range ahead {
		hold = append(hold, m.rows[index].sess.ID)
	}
	return hold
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
// or a short host passes this poll by, and the next pass asks again.
func (m *Model) triageWarmCmd() tea.Cmd {
	sess, ok := m.triageWarmCandidate()
	if !ok {
		return nil
	}
	pacer := m.relaunchPacer()
	if pacer == nil {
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
		slot, _, err := pacer.TryWarm(id, triageWarmAhead)
		return triageWarmMsg{id: id, slot: slot, err: err}
	}
}

func (m *Model) warmNextTriageSession(msg triageWarmMsg) {
	if msg.err != nil {
		return
	}
	// The handoff can run before this message. Recheck the queue so the
	// detached launch still follows the operator's current queue; a turn
	// taken for a sleeper that is no longer next goes back.
	sess, ok := m.triageWarmCandidate()
	if !ok || sess.ID != msg.id || !m.isHibernated(sess) {
		m.writePaceOffLoop(msg.slot.Cancel)
		return
	}
	if err := m.launchInSlot(msg.slot, sess.ID, func() error { return m.wakeHibernatedSession(sess) }); err != nil {
		if m.triageWarm.failed == nil {
			m.triageWarm.failed = make(map[string]bool)
		}
		m.triageWarm.failed[sess.ID] = true
		logging.Warn("could not warm the next triage session", "session", sess.ID, logging.Err(err))
		return
	}
	if m.triageWarm.launched == nil {
		m.triageWarm.launched = make(map[string]triageWarmLaunch, triageWarmAhead)
	}
	m.triageWarm.launched[sess.ID] = triageWarmLaunch{launchedAt: time.Now(), lastStatusAt: sess.LastStatusAt}
	if m.triageWarm.warmed == nil {
		m.triageWarm.warmed = make(map[string]bool, triageWarmAhead)
	}
	m.triageWarm.warmed[sess.ID] = true
	m.rebuildRows()
	m.requestRefresh()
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
