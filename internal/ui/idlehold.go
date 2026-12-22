package ui

import (
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/promptcache"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A Claude session's prompt cache lives an hour from its last turn. Waking a
// session whose cache is that old re-creates the whole prefix, about 141k
// tokens on an average managed session, so a notice nobody is waiting on is
// cheaper held until the session's next turn: a keep-alive, the user, or an
// urgent message. That turn re-warms the cache, and the held notice goes in
// after it at the price of the notice alone.
const (
	// idleHoldAfter is five minutes short of the hour, so a notice that
	// arrives as the cache-warden's keep-alive becomes due waits for it
	// rather than racing it.
	idleHoldAfter = 55 * time.Minute
	// idleHoldRecheck spaces the transcript reads a held head costs: the
	// cache age only changes when a turn runs, and a turn is not missed by
	// noticing it this much later.
	idleHoldRecheck = 30 * time.Second
)

type idleHoldCheck struct {
	messageID int64
	at        time.Time
	held      bool
}

// holdable reports whether msg may wait for sess's next turn. Only notices
// nothing is waiting on qualify: a child's turn-ended notice while another of
// the recipient's children still works (the last one always goes in, so a
// parent waiting on its fan-out is never stalled), and an extension message
// whose subject opts in with extension.IdleHoldSubjectPrefix. The user's own
// words, interrupts, dialogs, dead or errored children and every agent
// message go in as they always did.
func (p *poller) holdable(sess store.Session, msg store.InboxMessage) bool {
	if msg.Interrupt || !msg.ClaimedAt.IsZero() || msg.SenderID == snippetSenderID ||
		store.SpeaksAsOperator(msg.SenderID) || store.FromOperator(msg.SenderID) {
		return false
	}
	if _, ok := store.ExtensionSender(msg.SenderID); ok {
		return strings.HasPrefix(msg.Subject, extension.IdleHoldSubjectPrefix)
	}
	if !store.ChildRestNotice(msg.Subject) || store.Quiet(msg.Subject) || !endsATurn(msg.Body) {
		return false
	}
	kids, err := p.store.LiveChildren(sess.ID)
	if err != nil {
		return false
	}
	for _, kid := range kids {
		if kid.ID != msg.SenderID && (kid.Status == status.Working || kid.Status == status.Background) {
			return true
		}
	}
	return false
}

// idleHold decides what, if anything, goes into sess now. A holdable head
// whose recipient's cache is cold is held; an unheld message queued behind it
// goes in in its place, so a held notice never delays anything urgent. The
// returned message is the one to deliver, and held reports that nothing
// should be.
func (p *poller) idleHold(sess store.Session, head store.InboxMessage, now time.Time) (store.InboxMessage, bool) {
	if !p.headHeld(sess, head, now) {
		return head, false
	}
	queued, err := p.store.QueuedMessages(sess.ID, coalesceReadLimit)
	if err != nil {
		return head, false
	}
	for _, msg := range queued {
		if msg.ID == head.ID || store.Quiet(msg.Subject) {
			continue
		}
		if !p.holdable(sess, msg) {
			return msg, false
		}
	}
	return head, true
}

// headHeld reports whether head is holdable and sess's last turn is
// idleHoldAfter old or more. The verdict is kept for idleHoldRecheck, since
// it costs a children query and a transcript read. A session whose
// transcript cannot be read -- another tool, a moved file -- is never held:
// an unknown age is not a reason to delay anything.
func (p *poller) headHeld(sess store.Session, head store.InboxMessage, now time.Time) bool {
	p.idleHoldMu.Lock()
	defer p.idleHoldMu.Unlock()
	last, seen := p.idleHolds[sess.ID]
	if seen && last.messageID == head.ID && now.Sub(last.at) < idleHoldRecheck {
		return last.held
	}
	held := false
	var idle time.Duration
	if p.holdable(sess, head) {
		if p.cacheState == nil {
			reader := promptcache.NewReader(promptcache.DefaultRoot())
			p.cacheState = func(s store.Session) promptcache.State { return reader.Lookup(s.Cwd, s.AgentSessionID) }
		}
		state := p.cacheState(sess)
		idle = now.Sub(state.LastTurnAt)
		held = state.Known && !state.LastTurnAt.IsZero() && idle >= idleHoldAfter
	}
	if held && (!seen || last.messageID != head.ID || !last.held) {
		logging.Info("holding a notice for an idle session's next turn",
			"session", sess.ID, "message", head.ID, "idle", idle.Round(time.Minute))
	}
	if p.idleHolds == nil {
		p.idleHolds = map[string]idleHoldCheck{}
	}
	p.idleHolds[sess.ID] = idleHoldCheck{messageID: head.ID, at: now, held: held}
	return held
}
