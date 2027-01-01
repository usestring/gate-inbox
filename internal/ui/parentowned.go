package ui

import (
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Whose question is it?
//
// Triage is the queue of what needs a person, and it drew every child that
// had stopped, on the reasoning that a child blocked on a question is exactly
// what the view exists to surface. That was right while nothing else could
// answer one. It is not right now: a child's question goes to its parent, and
// the parent -- which chose the task and wrote the prompt -- answers it. Nine
// children of one live parent put nine rows in front of the operator for nine
// questions they were never going to be the one to answer, and the fan-out's
// own owner is one row further down the same queue.
//
// So a child whose parent is on it stays folded in triage, and one whose
// parent is not still surfaces. Nobody is on it when the parent is dead,
// archived, or waiting on a person itself: a parent standing on its own
// question is in the queue, not working through it.
//
// Nor when the parent's pane has gone. A row keeps the status of its last
// poll, so a session whose CLI has exited reads as idle until something
// notices -- and an idle row with no process behind it answers nothing. Live
// on the board is the test, not the status the row happens to carry.
//
// And only a wait the parent can actually take off it. answer_session types
// keys into a dialog; it cannot grant a permission prompt, which asks whether
// this program may do something and is the operator's to answer, and it has
// nothing to press on a plain-text question. Folding one of those away left
// it hidden from the only person who could answer it, for the whole grace
// period, on the strength of a message telling the parent it could not help.
//
// Nor a question headed Approval. The child is asking for the operator's own
// go, which the parent may only carry word for word: it has to put the same
// question to the operator and key back what they chose. Folding it away made
// the operator wait on that round trip, and answer in the parent's pane a
// question the child's own pane was already showing them. Shown in triage, it
// is answered where it was asked. Once the parent has put its copy to the
// operator, though, that copy is the one shown; see heldask.go.
//
// And the fold is not forever. A parent that has been told and has not acted
// is indistinguishable, from here, from one that never will, so a question
// left standing past ownedGrace goes back to the operator. Hiding it for good
// on the strength of a message somebody may never read would be trading one
// missed question for a silent one.

// ownedGrace is how long a parent gets to deal with its child's question
// before the operator is shown it anyway. Long enough for a parent mid-turn
// to finish and read its inbox, short enough that a wedged one does not sit
// on a blocked child for an afternoon.
const ownedGrace = 15 * time.Minute

// triageLiveness is evidence from one background scan. It answers whether
// triage may leave a question to its parent, and whether a key that enters a
// row can skip asking tmux (paneUp).
type triageLiveness struct {
	at   time.Time
	live map[string]triagePaneBinding
}

type triagePaneBinding struct {
	socket, pane string
	launchTime   time.Time
}

func triageLivenessFromScan(at time.Time, sessions []store.Session, pids map[string]int) triageLiveness {
	live := make(map[string]triagePaneBinding, len(pids))
	for _, sess := range sessions {
		if pids[sess.ID] > 0 {
			live[sess.ID] = triagePaneBinding{sess.TmuxSocket, sess.TmuxPaneID, sess.LaunchTime()}
		}
	}
	return triageLiveness{at: at, live: live}
}

// scanSawLive reports whether the latest scan saw sess's pane up, on the pane
// and launch the row holds now. False is no answer, not a dead pane: the scan
// may be old, or the row relaunched since.
func (m *Model) scanSawLive(sess store.Session, now time.Time) bool {
	snapshot := m.triageLiveness
	// Allow a normal poll to be late without trusting an old scan forever.
	if now.Sub(snapshot.at) >= max(tmux.ScanTimeout, 2*m.cfg.PollInterval.Duration) {
		return false
	}
	binding, ok := snapshot.live[sess.ID]
	return ok && binding.socket == sess.TmuxSocket && binding.pane == sess.TmuxPaneID &&
		binding.launchTime.Equal(sess.LaunchTime())
}

// parentOwns reports whether child's question is its parent's to answer right
// now, which is what lets triage leave it out.
func (m *Model) parentOwns(child store.Session, now time.Time) bool {
	// A question the parent has already put to the operator is answered on
	// the parent's row, whatever it is headed; see heldask.go.
	if m.parentHolds(child, now) {
		return true
	}
	// Whose question it is, is whose spawn it was. Reading it off the tree
	// folded a grandchild's question away because a root was live, when the
	// session that could actually answer it was somebody else entirely.
	spawner := store.TrackerOf(child)
	if spawner == "" {
		return false
	}
	// An extension saying the child needs a person is an escalation past
	// its parent, not a question for it: folding it away would hide the
	// child and leave the parent queued at its own tier. See Attention.
	if m.extAttention[child.ID].NeedsPerson {
		return false
	}
	parent, ok := m.sessionByID(spawner)
	if !ok || parent.Archived || parent.Status == status.Dead {
		return false
	}
	// Only fresh evidence for this binding can justify hiding a question.
	if !m.scanSawLive(parent, now) {
		return false
	}
	// A parent blocked on its own question answers nothing until somebody
	// answers that one, so its children are the operator's after all --
	// unless an extension is answering the parent's.
	if m.needsPerson(parent) {
		return false
	}
	if !m.answerableWait[child.ID] {
		return false
	}
	if !child.LastStatusAt.IsZero() && now.Sub(child.LastStatusAt) > ownedGrace {
		return false
	}
	return true
}

// asksForApproval reports whether the dialog on pane holds an unanswered
// question headed Approval, which makes the wait the operator's however live
// its parent is. asked is the child's own record of the call: a lone
// question draws its header as a chip the screen reader does not take, so
// the header comes from what the child asked.
func asksForApproval(tool, pane string, asked []convo.AskQuestion) bool {
	reading, _ := dialog.ReadQuestions(tool, pane, asked)
	return slices.ContainsFunc(reading.Questions, func(q dialog.Question) bool {
		return !q.Answered && dialog.IsApproval(q.Header)
	})
}
