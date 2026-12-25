package ui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A mute is the operator saying "I have dealt with this one, walk past it".
//
// Answering a session does not clear its status until the poller sees the
// pane change, so a mute prevents the queue from returning work just answered.
//
// A mute is deliberately not a stored flag on the session. It says nothing
// about the session; it records what the operator has already looked at, so
// it lives for as long as the drain does and no longer.
type muteMark struct {
	// status and at are the state the session was in when it was muted.
	// A mute covers that state only: the moment the session moves on --
	// a new question, a new error, a run that finishes -- it is a thing
	// the operator has not seen, and the mute lapses on its own. Nothing
	// has to remember to clear it.
	status string
	at     time.Time
	// settle, when set, keys the mute to an answer seen landing at that
	// instant instead of to the state. The state the session was left in is
	// stale by then -- the answer moved it on and the board has not polled
	// since -- so the mute holds until a poll listed after the landing shows
	// the turn the answer started, and whatever the board reports from then
	// is the session's own news. See answerSettled.
	settle time.Time
}

// settleHold caps how long an answer seen landing keeps a session off the
// walk while the board still reads the state it was answered in. Held to the
// state alone, a session whose answer changed nothing the poller sees would
// stay muted for the rest of the drain.
const settleHold = 30 * time.Second

// answerSettled reports whether the board has caught up with an answer seen
// landing at landed on sess, which was in state st since at when it was
// answered: a poll listed after the landing reports the turn the answer
// started, or settleHold has passed without one.
//
// A poll listed after the landing is not enough on its own. The agent's
// hooks and transcript report the new turn a beat after it takes the answer,
// so the first such poll often still reads the finish or question just
// answered, and a drain trusting it handed the operator straight back into
// the session they had left, by then at work.
func answerSettled(sess store.Session, st string, at, landed, asOf time.Time) bool {
	if !asOf.After(landed) {
		return false
	}
	return turnSeen(sess, st, at) || !asOf.Before(landed.Add(settleHold))
}

// turnSeen is whether sess has moved on from state st entered at at.
// Acknowledging a finish turns it idle under the same LastStatusAt; that is
// the finish answered, seen, not a turn after it.
func turnSeen(sess store.Session, st string, at time.Time) bool {
	if sess.LastStatusAt.After(at) {
		return true
	}
	if sess.Status == st {
		return false
	}
	acked := st == status.Finished && sess.Status == status.Idle && sess.Acked
	return !acked
}

// muteUntilSeen silences sess until the board has seen the turn the answer
// seen landing at at started; see answerSettled.
func (m *Model) muteUntilSeen(sess store.Session, at time.Time) {
	if m.muted == nil {
		m.muted = map[string]muteMark{}
	}
	m.muted[sess.ID] = muteMark{status: sess.Status, at: sess.LastStatusAt, settle: at}
}

// mute silences one session in the state it is in now. Muting a session
// twice is not an error: the second call re-reads the state, which is what
// makes muting a session that has since moved on cover the new state.
func (m *Model) mute(sess store.Session) {
	if m.muted == nil {
		m.muted = map[string]muteMark{}
	}
	m.muted[sess.ID] = muteMark{status: sess.Status, at: sess.LastStatusAt}
}

func (m *Model) unmute(id string) {
	delete(m.muted, id)
}

// isMuted reports whether triage should walk past this session, dropping a
// mark the session has outgrown as it goes so the map cannot accumulate
// stale entries for sessions that keep working. It is called from the rail's
// render as well as from the advance, which is why the drop happens here
// rather than in a sweep: one definition, and the marker the row paints can
// never disagree with the queue the hand-over key walks.
func (m *Model) isMuted(sess store.Session) bool {
	mark, ok := m.muted[sess.ID]
	if !ok {
		return false
	}
	if !mark.settle.IsZero() {
		if !answerSettled(sess, mark.status, mark.at, mark.settle, m.statusesAsOf) {
			return true
		}
		delete(m.muted, sess.ID)
		return false
	}
	if sess.Status == mark.status && !sess.LastStatusAt.After(mark.at) {
		return true
	}
	// A keep-alive turn since the mark ends in a fresh finish with nothing
	// in it, so the mark still covers everything the session holds. Letting
	// it lapse handed a warm session back on every keep-alive. See
	// chorerest.go.
	if m.choreSince(sess, mark.at) {
		return true
	}
	// Leaving or skipping a finished session acknowledges it, which turns it
	// idle and acked under the same LastStatusAt. That is the finish the mark
	// was made on, seen, not news; smart triage still scores it, so letting
	// the mark lapse here would hand it straight back.
	if mark.status == status.Finished && sess.Status == status.Idle && sess.Acked && sess.LastStatusAt.Equal(mark.at) {
		return true
	}
	delete(m.muted, sess.ID)
	return false
}

// clearMutes starts a fresh pass. Entering triage is the gesture that asks
// for one -- the whole queue, from the top -- so the marks a previous drain
// left do not silently hide rows from a user who has just asked to see what
// needs them.
func (m *Model) clearMutes() {
	m.muted = nil
	m.triageDeferred = nil
}

func (m *Model) deferTriageSession(id string) {
	m.triageDeferred = slices.DeleteFunc(m.triageDeferred, func(deferred string) bool { return deferred == id })
	m.triageDeferred = append(m.triageDeferred, id)
	m.rebuildRows()
}

// pruneMutes drops marks and deferrals for sessions no longer on the board,
// so a long-lived drain does not retain every session it has seen. A review's
// deferral stays while its pull request still has an ask.
func (m *Model) pruneMutes(sessions []store.Session) {
	if len(m.muted) == 0 && len(m.triageDeferred) == 0 {
		return
	}
	live := make(map[string]bool, len(sessions)+len(m.reviews))
	for _, sess := range sessions {
		live[sess.ID] = true
	}
	for _, r := range m.reviews {
		live[reviewTriedKey(r)] = true
	}
	m.triageDeferred = slices.DeleteFunc(m.triageDeferred, func(id string) bool { return !live[id] })
	for id := range m.muted {
		if !live[id] {
			delete(m.muted, id)
		}
	}
}

// dismissSelected is the row's "I have handled this" key. On a finished
// session it does what it always did -- marks it idle and acked, which is a
// real state change the store keeps -- and on a session that is waiting,
// errored or idle, where there is no state the manager may change on the
// operator's behalf, it mutes instead. Both readings are the same request:
// take this off my queue. Pressed a second time on a muted row it un-mutes,
// which is the only way back for a row silenced by mistake.
func (m *Model) dismissSelected() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok || sess.Archived {
		return m, nil
	}
	m.errBar.text = ""
	// Dismissing is handling the queue by hand rather than walking it, so a
	// drain left open by an earlier handover ends here.
	m.triageResume = false
	if m.isMuted(sess) {
		m.unmute(sess.ID)
		return m, nil
	}
	// A persistent mute is the operator's own mark, so the skip key on one is
	// the request to take it back: the row returns to triage.
	if sess.Muted {
		return m.setMuted(sess, false)
	}
	if acknowledgeable(sess) {
		if err := m.queueWrite(func(st *store.Store) error { return st.AcknowledgeFinished(sess.ID) }); err != nil {
			m.errBar.text = err.Error()
			return m, nil
		}
		m.requestRefresh()
		return m, nil
	}
	if !m.triageWalkable(sess) {
		m.errBar.text = m.displayName(sess) + " is not waiting on you — nothing to dismiss"
		return m, nil
	}
	m.mute(sess)
	return m, nil
}

// triageHandoffKey is the hand-over key's older spelling, for a keyboard where
// the chord is awkward to reach: § sits unused on the ISO layout, and a drain
// is one gesture repeated until the queue is empty.
//
// Focused it is the alias whether or not triage is on, so the one key always
// means the same thing -- hand over in triage, back to the manager outside it
// -- rather than reaching the agent in one mode and not the other. That costs
// the pane a § it will almost never want, and buys an exit the operator does
// not have to think about.
const triageHandoffKey = "§"

// skipSelected is the row's skip key: the dismiss above, and in triage the
// handover after it, so a drain can be walked from the list without entering
// a session first. Outside triage there is no queue to walk, so it dismisses
// and stays put. A muted row is only un-muted: bringing a row back is not a
// request for the next one.
func (m *Model) skipSelected() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok || sess.Archived {
		return m, nil
	}
	if m.isMuted(sess) {
		m.unmute(sess.ID)
		return m, nil
	}
	if sess.Muted {
		return m.setMuted(sess, false)
	}
	if !m.triage {
		return m.dismissSelected()
	}
	m.errBar.text = ""
	if acknowledgeable(sess) {
		if err := m.queueWrite(func(st *store.Store) error { return st.AcknowledgeFinished(sess.ID) }); err != nil {
			m.errBar.text = err.Error()
			return m, nil
		}
		// Smart triage still scores a seen finish, so the skip mutes it too
		// for the walk to get past it. See isMuted.
		m.mute(sess)
		m.requestRefresh()
	} else if m.triageWalkable(sess) {
		m.mute(sess)
	} else {
		m.errBar.text = m.displayName(sess) + " is not waiting on you — nothing to skip"
		return m, nil
	}
	if cmd := m.advanceTriage(sess.ID); cmd != nil {
		return m, cmd
	}
	// The queue is drained. Saying so is worth a line here in a way it is not
	// focused, where the same ending drops the operator back onto the list
	// and the empty rail is the answer; from the list nothing moves. A
	// session that refused to be entered has already said why, and that is
	// the more useful answer of the two.
	if m.errBar.text == "" {
		m.errBar.text = "nothing else in the queue is waiting on you or idle"
	}
	return m, nil
}
