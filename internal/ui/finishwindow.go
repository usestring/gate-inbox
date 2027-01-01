package ui

// The finish check at the front of the queue. A rest the drain is about to
// hand over is checked first, its check-in goes as soon as the verdict says
// it waits on the operator, and the drain gives the check a few seconds
// before handing the row over. Without this the drain often reached a row
// before its check ran, or opened it inside the check-in's delay, and the
// operator had to ask the session whether it was done.
//
// The window is the drain's next triageWarmAhead handoffs, the same
// triageUpcoming reading the warm pass and the rail's next marker use. The
// hold never changes that reading: a held row stays in the window, so the
// check that is meant to read it still does. Only the handover, and the
// marker that names it, pass over a held row. A rest the check has just
// prompted is passed over too, for finishPromptHold from the send.

import (
	"time"

	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// finishHoldLimit bounds how long the drain passes over a row whose check has
// not answered, counted from when the row entered the window. The classifier
// call itself gives up after jevFinishTimeout.
const finishHoldLimit = 10 * time.Second

// finishPromptHold is how long the drain passes over a rest the check has just
// prompted, from the send. The landing the send armed is walked past already,
// but it lapses when the agent is not seen taking the line, and the row reads
// finished until a poll shows the turn the prompt started.
const finishPromptHold = 5 * time.Second

// finishWindowEntry is when one finish of a row entered the window, and
// finishPrompted when the check's prompt to one went out.
type finishWindowEntry struct {
	identity string
	since    time.Time
}

type finishPrompted struct {
	identity string
	at       time.Time
}

// finishWindow is the sessions among the drain's next handoffs, in the order
// it will hand them over. Nil outside triage.
func (m *Model) finishWindow() []store.Session {
	if !m.triage {
		return nil
	}
	ahead := m.triageAhead(m.triageDrainFrom())
	window := make([]store.Session, 0, len(ahead))
	for _, index := range ahead {
		if sess, ok := m.sessionByID(m.rows[index].sess.ID); ok {
			window = append(window, sess)
		}
	}
	return window
}

func (m *Model) inFinishWindow(id string) bool {
	for _, sess := range m.finishWindow() {
		if sess.ID == id {
			return true
		}
	}
	return false
}

// finishRest is whether a row's status is a rest the check reads. In the
// window that includes idle: leaving a row acknowledges its finish to idle,
// and the drain still hands it over. Background and Delegating rows are
// never checked: they mostly resume on their own, and a dialog the check-in
// opens would hold their children's reports.
func finishRest(st string, inWindow bool) bool {
	return st == status.Finished || inWindow && st == status.Idle
}

// jevFinishCovered is whether the check may read a row at all: a Claude row,
// or Codex with the close-out check on, that the manager started.
func (m *Model) jevFinishCovered(sess store.Session) bool {
	tool := historyToolFormats(m.cfg)[sess.Tool]
	covered := tool == search.ToolClaude || tool == search.ToolCodex && m.cfg.FinishCheck.ClosesOut()
	return covered && !sess.Archived && sess.TmuxPaneID == ""
}

// noteFinishWindow records when each finish in the window entered it, which
// starts its hold's clock, and forgets finishes that are over.
func (m *Model) noteFinishWindow(window []store.Session) {
	now := m.now()
	for id, entry := range m.jevFinish.window {
		if sess, ok := m.sessionByID(id); !ok || jevFinishIdentity(sess) != entry.identity {
			delete(m.jevFinish.window, id)
		}
	}
	for _, sess := range window {
		identity := jevFinishIdentity(sess)
		if entry, ok := m.jevFinish.window[sess.ID]; ok && entry.identity == identity {
			continue
		}
		if m.jevFinish.window == nil {
			m.jevFinish.window = map[string]finishWindowEntry{}
		}
		m.jevFinish.window[sess.ID] = finishWindowEntry{identity: identity, since: now}
	}
}

// finishHoldActive is whether a hold can help at all: the check on, acting on
// its verdicts, with a key and transcripts to read.
func (m *Model) finishHoldActive() bool {
	fc := m.cfg.FinishCheck
	// While the check holds its sends for the notice no verdict is coming,
	// so a finished row goes to the inbox as if the check were off.
	return m.triage && m.jevFinishCheck && !m.finishCheckWaits && fc.ClosesOut() && !fc.CollectOnly && m.conversation != nil && m.jevAPIKey() != ""
}

// finishCheckPending is whether the check still owes this rest something: a
// call not yet made, one in flight, or a check-in not yet sent. A finish whose
// call failed is not waited on, and nor is one the check read and could not
// use (an unreadable transcript answers at once, with nothing asked).
func (m *Model) finishCheckPending(sess store.Session) bool {
	if !m.jevFinishCovered(sess) || !finishRest(sess.Status, true) || m.jevFinishAttended(sess) {
		return false
	}
	identity := jevFinishIdentity(sess)
	if f, ok := m.jevFinish.failed[sess.ID]; ok && f.identity == identity {
		return false
	}
	if m.jevFinish.checked[sess.ID] != identity || m.jevFinish.inFlight == sess.ID {
		return true
	}
	ask, ok := m.jevFinish.pendingAsk[sess.ID]
	return ok && ask.identity == identity
}

// finishHoldUntil is when the drain stops passing over sess for its check,
// zero when it should not. record starts the clock for a row no poll pass has
// seen in the window yet; the rail's marker only peeks.
func (m *Model) finishHoldUntil(sess store.Session, now time.Time, record bool) time.Time {
	if !m.finishHoldActive() || !m.finishCheckPending(sess) {
		return time.Time{}
	}
	identity := jevFinishIdentity(sess)
	since := now
	if entry, ok := m.jevFinish.window[sess.ID]; ok && entry.identity == identity {
		since = entry.since
	} else if record {
		if m.jevFinish.window == nil {
			m.jevFinish.window = map[string]finishWindowEntry{}
		}
		m.jevFinish.window[sess.ID] = finishWindowEntry{identity: identity, since: now}
	}
	if until := since.Add(finishHoldLimit); now.Before(until) {
		return until
	}
	return time.Time{}
}

// noteFinishPrompt starts the hold on a rest the check's prompt just went out
// to. A send that failed never gets here, so it holds nothing.
func (m *Model) noteFinishPrompt(sess store.Session, text string) {
	if !isCloseoutPrompt(text) {
		return
	}
	now := m.now()
	for id, p := range m.jevFinish.prompted {
		if !now.Before(p.at.Add(finishPromptHold)) {
			delete(m.jevFinish.prompted, id)
		}
	}
	if m.jevFinish.prompted == nil {
		m.jevFinish.prompted = map[string]finishPrompted{}
	}
	m.jevFinish.prompted[sess.ID] = finishPrompted{identity: jevFinishIdentity(sess), at: now}
}

// finishPromptHoldUntil is when the drain stops passing over sess for a prompt
// the check sent it, zero once the rest is over or the hold has run out. It
// applies wherever the row sits in the queue and is never waived, since
// handing over a row just prompted shows the operator a turn starting.
func (m *Model) finishPromptHoldUntil(sess store.Session, now time.Time) time.Time {
	p, ok := m.jevFinish.prompted[sess.ID]
	if !ok || p.identity != jevFinishIdentity(sess) || !finishRest(sess.Status, true) {
		return time.Time{}
	}
	if until := p.at.Add(finishPromptHold); now.Before(until) {
		return until
	}
	return time.Time{}
}

// nextTriageHandover is the step a handover from leftID would make now: the
// first not held for its finish check or a prompt it sent, else the first
// held one, which is the one the drain hands over at the bound. The rail's
// marker reads it so that it names what the drain will do.
func (m *Model) nextTriageHandover(leftID string) (triageStep, bool) {
	tried := map[string]bool{}
	now := m.now()
	var held triageStep
	heldFound := false
	sessions := 0
	for {
		step, ok := m.nextTriageStep(leftID, tried)
		if !ok {
			return held, heldFound
		}
		if step.isReview() {
			return step, true
		}
		sessions++
		sess := m.rows[step.row].sess
		if m.triageHasHeadPane(step.row) {
			return step, true
		}
		prompted := !m.finishPromptHoldUntil(sess, now).IsZero()
		if !prompted && (sessions > triageWarmAhead || m.finishHoldUntil(sess, now, false).IsZero()) {
			return step, true
		}
		tried[step.triedKey(m)] = true
		if !heldFound {
			held, heldFound = step, true
		}
	}
}
