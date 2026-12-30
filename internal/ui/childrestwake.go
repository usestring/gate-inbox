package ui

import (
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A parent whose children's rests are not relayed.
//
// With child rests off, nothing types a child's result into its parent, and
// the operator is the one who carries it. The queue has to show them where.
// A parent that ended its turn while a child ran, and that the operator then
// looked at, rests idle and acknowledged; while the child runs it reads
// delegating and triage leaves it out, which is right. When the last child
// stops, the overlay lifts and the parent reads idle and acknowledged again:
// already seen, so never news, and the child is not handed over either,
// because a live parent takes its children's results (see triageHandable).
// Nobody heard about the result. In the week to 2026-12-30, 26 parents sat
// resting more than two hours after a child stopped, until a person happened
// to prompt them; that counts every cause, and this is one.
//
// So the pass that sees the child come to rest takes back the parent's
// acknowledgement and stores it finished, which is what it would read had
// the operator not looked yet. The row is written finished, not only
// unacknowledged: a stored idle is not a turn in flight, so a tool whose
// pane has no finished marker would derive idle again from it, and the
// write stamps a new LastStatusAt, so the parent ranks by when the result
// came back rather than by its own turn end hours earlier.
//
// It keys on the pass's own transitions rather than on remembering which
// parents read delegating last pass: a board restarted while a child ran
// still sees that child move from working to rest on its first pass.

// restWakesParent reports whether sess, moving from its row's status to
// newStatus in this pass, is a rest its unrelayed parent should come back to
// the queue for. Background is not one: the shell it left running wakes it
// into another turn, and that turn's end is.
func (p *poller) restWakesParent(sess store.Session, newStatus string) bool {
	if p.delivery.RelaysChildRests() || !store.OwesResult(sess.Status) || !wakingRests[newStatus] {
		return false
	}
	return p.reportsRests(sess) && !p.notItsOwnRest(sess, newStatus)
}

// wakingRests is the statuses a child can stop in that leave its parent
// nothing more to wait for.
var wakingRests = map[string]bool{
	status.Finished: true,
	status.Idle:     true,
	status.Errored:  true,
	status.Dead:     true,
}

// unrelayedParentWakes is the row state that returns to the queue each
// parent the children in rested have just stopped owing: one resting idle and
// acknowledged, unmuted and with nothing else still owed to it. rested is the
// rows before their transitions; sessions is this pass's rows, which it
// updates in place for what it wakes.
//
// It walks up the tree. A parent whose fan-out has ended has itself stopped
// owing its own parent, whether or not it was acknowledged, so the walk
// carries on while each row it reaches rests at the end of its fan-out.
// A parent still held by another child, or one that is working, waiting,
// errored or gone, stops it: that row still owes its own parent a result, or
// was never holding it.
func (p *poller) unrelayedParentWakes(sessions []store.Session, rested []store.Session) ([]store.DerivedState, []transition, error) {
	if len(rested) == 0 {
		return nil, nil, nil
	}
	overlay, err := p.delegated(sessions)
	if err != nil {
		return nil, nil, err
	}
	index := make(map[string]int, len(sessions))
	for i, sess := range sessions {
		index[sess.ID] = i
	}
	var states []store.DerivedState
	var moved []transition
	visited := map[string]bool{}
	for _, child := range rested {
		for id := store.TrackerOf(child); id != "" && !visited[id]; {
			visited[id] = true
			i, ok := index[id]
			if !ok {
				break
			}
			parent := sessions[i]
			if parent.Archived || !store.Delegates(parent.Status) || overlay[i].Status == status.Delegating {
				break
			}
			if _, pinned := p.pinnedStatus(parent.ID); pinned {
				break
			}
			if parent.Status == status.Idle && parent.Acked && !parent.Muted {
				unacked := false
				states = append(states, store.DerivedState{ID: parent.ID, Status: status.Finished, Acked: &unacked})
				moved = append(moved, transition{id: parent.ID, from: parent.Status, to: status.Finished})
				sessions[i].Status, sessions[i].Acked = status.Finished, false
				logging.Info("returned a parent to the queue: its last child came to rest and rests are not relayed",
					"session", parent.ID, "child", child.ID)
			}
			if !p.reportsRests(parent) {
				break
			}
			id = store.TrackerOf(parent)
		}
	}
	return states, moved, nil
}
