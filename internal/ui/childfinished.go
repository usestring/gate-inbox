package ui

import (
	"errors"
	"fmt"
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Telling a parent its child has come to rest.
//
// A parent hears when its child stops on a question. It hears nothing when
// the child finishes, which is the other half of the same problem: a session
// that fanned out five children and did not block on them has no signal that
// any of them are done, so it either polls list_sessions on a hunch or waits
// for a person to tell it. wait_for_session is the existing answer and it is
// the wrong shape for a fan-out -- it blocks on one named child, so a parent
// that wants to keep working while five run cannot use it, and a parent that
// uses it is doing nothing until that one child returns.
//
// The message is a fact, not a result. What the child actually produced is in
// its own transcript, and read_session is how the parent gets it: a status is
// the board's reading of a screen, so "finished" means the turn ended, never
// that the work is right.
//
// Errored and dead are relayed for the stronger version of the same reason. A
// child that died will not come back on its own, and a parent that never
// learns that waits for work nobody is doing.

// restRelay is what a parent is told about each status a child can come to
// rest in. Keyed by status so a status that grows a new meaning cannot fall
// into a default and be described wrongly, and carrying the whole message
// rather than a phrase: a dead child has no turn that ended and no prompt to
// send to, so the tail that suits the other two is false for it twice over.
var restRelay = map[string]string{
	status.Finished: "has finished its turn. read_session on %[2]s shows what it did; an ended turn is not " +
		"proof the work is right. send_session gives it your next instruction.",
	// A child resting in background has ended its turn, and what it said in
	// that turn is usually the result its parent is waiting for; the shell or
	// query left behind it only means another turn will follow. Unrelayed, a
	// parent is told nothing until that work ends: on 2026-11-09 a child
	// posted its deploy report, went to background on a 30-minute telemetry
	// query, and its parent sat idle until the user prompted it by hand.
	status.Background: "has ended its turn with background work still running. read_session on %[2]s shows " +
		"what it said, usually its result; it takes another turn, relayed on its own, when that work ends. " +
		"send_session gives it your next instruction.",
	status.Errored: "has stopped with an error. read_session on %[2]s shows the screen with what failed; " +
		"send_session gives it your next instruction if it can go on.",
	status.Dead: "is gone: its pane has exited, so send_session cannot reach it. read_session on %[2]s shows " +
		"its last screen; revive_session brings it back with its conversation.",
}

// relayChildRest tells sess's parent that sess has come to rest.
//
// On the transition and only the transition, like the question relay beside
// it. The inbox's fingerprint window is the second guard and matters more
// here: this text does not vary, so a child a parent drives turn by turn --
// working, finished, working, finished -- is one message per window rather
// than one per turn.
func (p *poller) relayChildRest(sess store.Session, newStatus string) error {
	ending, atRest := restRelay[newStatus]
	if !atRest {
		return nil
	}
	// A pinned status is an extension's word, not a turn ending. The cache
	// warden pins a resting child while its keep-warm turn runs, from a
	// status read up to a tick earlier; when that differs from the row, the
	// pin itself was a transition, and on 2026-10-12 it woke the parent on
	// 32 of 38 keep-warms sent to children. A death still relays: a pin
	// holds only while the agent runs.
	if _, pinned := p.pinnedStatus(sess.ID); pinned && newStatus != status.Dead {
		return nil
	}
	// Nor is a turn the board asked a child to end. A child whose sandbox
	// stayed stale stops so the board can restart it, and the restart follows
	// within a sweep and tells it to carry on. On 2026-10-19 a parent read
	// "has finished its turn", then read the child four seconds later as
	// working on the restart's prompt. Its rest comes when the restarted turn
	// ends; a restart that fails leaves the row dead, which relays.
	if newStatus == status.Finished && p.hooks != nil && sessioncmd.AwaitingStaleRestart(p.hooks.StatusFile(sess.ID)) {
		return nil
	}
	// Background is a turn ending only when a turn was running. A resting
	// child's row also moves between finished and background with no turn
	// at all, as its shell's output starts and stops, and each move would
	// otherwise wake the parent with a notice that differs from the last.
	// sess is the row before this transition.
	if newStatus == status.Background && sess.Status != status.Working {
		return nil
	}
	return p.enqueueChildRest(sess, newStatus, childRestMessage(sess, ending))
}

// enqueueChildRest puts body in the queue of sess's spawner, under the
// child's rest subject, unless nobody tracks the child or it is not one
// whose rests are news.
func (p *poller) enqueueChildRest(sess store.Session, newStatus, body string) error {
	// The spawner hears, not the row's parent: see relayChildQuestion.
	spawner := store.TrackerOf(sess)
	if spawner == "" || sess.Archived {
		return nil
	}
	// Nor a silent role's rest: see relayChildQuestion.
	if sessionhooks.Role(sess.Role).Silent {
		return nil
	}
	// A session's own terminal is a child row too, and closing one is not an
	// event: the shell was opened to be used and then closed, by whoever
	// opened it. It reaches rest as dead and nothing else, since a shell
	// matches no status patterns.
	if p.shellTools[sess.Tool] {
		return nil
	}
	parent, err := p.store.Get(spawner)
	if err != nil {
		return ignoreDeletedSession(err)
	}
	if parent.Archived || parent.Status == status.Dead {
		return nil
	}
	// Under this child's own subject: a child that finishes, is sent on and
	// finishes again leaves its parent the current notice rather than a
	// stale one queued ahead of it.
	subject, err := p.childRestSubject(sess, parent, newStatus)
	if err != nil || subject == "" {
		return err
	}
	_, _, err = p.store.Enqueue(store.InboxMessage{
		SessionID:   parent.ID,
		SenderID:    sess.ID,
		SenderName:  sess.Name,
		Body:        body,
		Fingerprint: textfmt.Fingerprint(body),
		Subject:     subject,
		SentAt:      time.Now(),
	}, store.DefaultInboxLimits)
	if err != nil {
		logging.Info("child rest not relayed to its parent",
			"session", sess.ID, "parent", parent.ID, "status", newStatus, logging.Err(err))
		// A full queue is the one refusal that loses news: the parent is
		// never told this child stopped, and nothing retries. It reaches the
		// operator, since the sender is a child that has just gone quiet and
		// has no turn left to read an error in. The other two lose nothing --
		// a duplicate means the same news is already queued, and the
		// per-minute cap only bites a child relaying repeatedly, which the
		// subject above has already reduced to one live notice.
		if errors.Is(err, store.ErrInboxFull) {
			return fmt.Errorf("%s finished and %s was not told: its queue is full at %d messages it has not read",
				sess.Name, parent.Name, store.DefaultInboxLimits.QueueCap)
		}
		return nil
	}
	logging.Info("relayed a child's rest to its parent",
		"session", sess.ID, "parent", parent.ID, "status", newStatus)
	return nil
}

// childRestSubject is the subject a child's rest notice is queued under, or
// "" when it is not to be queued at all.
//
// A background rest is the one that does not wake the spawner on its own
// ([children] quiet_background_rest). The child has ended a turn, and what it
// said is often its result, but another turn follows when its work ends, and
// that rest is relayed on its own: so this notice is queued quiet, to go in
// beside the next message the spawner is given (coalescing), rather than
// starting a turn of its own. In one long-running coordinator session, 317 of
// 487 child rest notices were this one. Two cases keep the old behaviour. A
// louder notice from this child still queued is replaced, as before: the
// spawner is woken for it anyway, and should read the current state. And with
// coalescing off nothing would carry a quiet notice, so none is queued.
//
// Every other rest withdraws a quiet notice still queued from this child, so
// the spawner reads the finish, error or exit, not a stale background line
// beside it.
func (p *poller) childRestSubject(sess, parent store.Session, newStatus string) (string, error) {
	loud, quiet := store.ChildRestSubject(sess.ID), store.QuietChildRestSubject(sess.ID)
	if newStatus != status.Background || !p.quietBackground {
		_, err := p.store.Withdraw(parent.ID, sess.ID, quiet, time.Now())
		return loud, err
	}
	pending, err := p.store.Pending(parent.ID, sess.ID, loud)
	switch {
	case err != nil:
		return "", err
	case pending:
		return loud, nil
	case !p.coalesce:
		logging.Info("child background rest not relayed: quiet_background_rest is on and coalesce is off",
			"session", sess.ID, "parent", parent.ID)
		return "", nil
	}
	return quiet, nil
}

// childRestMessage is what the parent reads: which child, how it came to
// rest, and where the actual work is. It offers no summary of its own,
// because the board has none to give -- it read a screen.
func childRestMessage(sess store.Session, ending string) string {
	return fmt.Sprintf("%s (session %s), which you spawned, ", sess.Name, sess.ID) +
		fmt.Sprintf(ending, sess.Name, sess.ID)
}
