package ui

import (
	"fmt"
	"strings"

	"github.com/usestring/gate-inbox/internal/convo"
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
// that the work is right. The one exception is the links the child's last
// message gave, which the notice carries as the child wrote them: a PR or a
// report is usually what the parent spawned it for, and a parent that cannot
// read the child still learns it exists. On 2026-12-15 a child opened two
// PRs, ended each turn with background work running, and its parent -- whose
// read_session was failing -- heard only that turns had ended, until the
// operator asked about the PR.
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
	status.Finished: turnFinished + "; an ended turn is not proof the work is right.",
	// A child resting in background has ended its turn, and what it said in
	// that turn is usually the result its parent is waiting for; the shell or
	// query left behind it only means another turn will follow. Unrelayed, a
	// parent is told nothing until that work ends: on 2026-11-09 a child
	// posted its deploy report, went to background on a 30-minute telemetry
	// query, and its parent sat idle until the user prompted it by hand.
	status.Background: turnEnded + " with background work still running; its next turn is relayed on its own " +
		"when that work ends.",
	status.Errored: "has stopped with an error; read_session shows what failed.",
	status.Dead:    "is gone: its pane has exited, so send_session cannot reach it. revive_session brings it back with its conversation.",
}

// turnEnded opens every notice that only says a turn ended. A parent knows
// read_session and send_session from its tools; spelling them out cost every
// notice about 150 bytes. A dead or errored child is different news, and its
// notice says what to do.
const (
	turnFinished = "has finished its turn"
	turnEnded    = "has ended its turn"
)

// endsATurn reports whether a rest notice's body only says a turn ended.
func endsATurn(body string) bool {
	return strings.Contains(body, turnFinished) || strings.Contains(body, turnEnded)
}

// childRest records what to tell sess's parent when sess comes to rest.
//
// On the transition and only the transition, like the question relay beside
// it. A child a parent drives turn by turn -- working, finished, working,
// finished -- is one message per turn, because each turn end is news the
// parent is waiting for; rests it has not been shown yet fold into the newest
// (see store.queueChildRest).
func (p *poller) childRest(sess store.Session, newStatus string) *store.ChildRest {
	ending, atRest := restRelay[newStatus]
	// With rests off nothing is sent, so the checks below, which read the
	// store and the hooks' files, would be paid for nothing.
	if !atRest || !p.delivery.RelaysChildRests() {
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
	if p.notItsOwnRest(sess, newStatus) {
		return nil
	}
	rest := p.childRestNotice(sess, newStatus, childRestMessage(sess, ending))
	if rest != nil && endsATurn(ending) {
		rest.Body += turnLinks(childLastTurn(sess))
	}
	return rest
}

// notItsOwnRest reports whether sess moving to newStatus is a stop somebody
// else made rather than the child coming to rest on its own: a pin, a turn
// the board asked it to end, or a close somebody chose. Neither a rest notice
// nor an unrelayed parent's return to the queue (see childrestwake.go) is
// owed for one. sess is the row before the transition.
func (p *poller) notItsOwnRest(sess store.Session, newStatus string) bool {
	// A pinned status is an extension's word, not a turn ending. The cache
	// warden pins a resting child while its keep-warm turn runs, from a
	// status read up to a tick earlier; when that differs from the row, the
	// pin itself was a transition, and on 2026-10-12 it woke the parent on
	// 32 of 38 keep-warms sent to children. A death still relays: a pin
	// holds only while the agent runs.
	if _, pinned := p.pinnedStatus(sess.ID); pinned && newStatus != status.Dead {
		return true
	}
	// Nor is a turn the board asked a child to end. A child whose sandbox
	// stayed stale stops so the board can restart it, and the restart follows
	// within a sweep and tells it to carry on. On 2026-10-19 a parent read
	// "has finished its turn", then read the child four seconds later as
	// working on the restart's prompt. Its rest comes when the restarted turn
	// ends; a restart that fails leaves the row dead, which relays.
	if newStatus == status.Finished && p.hooks != nil && sessioncmd.AwaitingStaleRestart(p.hooks.StatusFile(sess.ID)) {
		return true
	}
	// Nor is a death somebody chose. An archive, kill, park or hibernate
	// records its end before it ends the pane, and whoever did it already
	// knows; the notice is for a child that crashed or exited on its own. In
	// the week to 2026-12-02, 25 of 40 such notices came 1 to 166 seconds
	// after the parent's own archive or a hibernate, and 19 of those woke the
	// parent for a turn that re-read a median 166k cached tokens.
	if newStatus == status.Dead && p.endedOnPurpose(sess) {
		return true
	}
	return false
}

// maxTurnLinks bounds the links a rest notice carries: a turn that lists a
// page of links is a report to read, not a notice.
const maxTurnLinks = 5

// turnLinks is the notice's tail naming the links in turn, or "" when it
// has none.
func turnLinks(turn string) string {
	links := turnURLs(turn, maxTurnLinks)
	if len(links) == 0 {
		return ""
	}
	return " Links in its last message: " + strings.Join(links, " ")
}

// childLastTurn is the last prose turn in sess's transcript, read from the
// file's tail; "" for a tool whose transcript the board does not read here.
// A seam so tests need no transcript on disk.
var childLastTurn = func(sess store.Session) string {
	if sess.Tool != "claude" || sess.AgentSessionID == "" {
		return ""
	}
	path := convo.TranscriptFor(convo.ClaudeHome(), sess.AgentSessionID, sess.Cwd)
	if path == "" {
		return ""
	}
	delta, err := convo.Since(path, 0)
	if err != nil {
		return ""
	}
	return delta.LastTurn()
}

// endedOnPurpose reports whether sess's current agent was ended by an
// operator, a parent or the board, rather than lost.
func (p *poller) endedOnPurpose(sess store.Session) bool {
	if p.store == nil {
		return false
	}
	end, err := p.store.SessionEnd(sess.ID)
	if err != nil {
		logging.Warn("could not read how a child ended; relaying its death", "session", sess.ID, logging.Err(err))
		return false
	}
	return end.Matches(sess)
}

// childRestNotice addresses a rest to the child's tracker. Shells and silent
// roles do not report rests.
func (p *poller) childRestNotice(sess store.Session, newStatus, body string) *store.ChildRest {
	if !p.delivery.RelaysChildRests() || !p.reportsRests(sess) {
		return nil
	}
	return &store.ChildRest{
		ParentID:  store.TrackerOf(sess),
		ChildName: sess.Name,
		Body:      body,
		Quiet:     newStatus == status.Background && p.quietBackground,
	}
}

// reportsRests reports whether sess is a child whose rests its parent hears
// of: tracked, live on the board, and neither a shell nor a silent role.
func (p *poller) reportsRests(sess store.Session) bool {
	return store.TrackerOf(sess) != "" && !sess.Archived &&
		!sessionhooks.Role(sess.Role).Silent && !p.shellTools[sess.Tool]
}

// childRestMessage is what the parent reads: which child, how it came to
// rest, and where the actual work is. It offers no summary of its own,
// because the board has none to give -- it read a screen.
func childRestMessage(sess store.Session, ending string) string {
	return fmt.Sprintf("%s (session %s), which you spawned, ", sess.Name, sess.ID) + ending
}
