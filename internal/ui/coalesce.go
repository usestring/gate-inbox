package ui

import (
	"fmt"
	"strings"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// Limits on one coalesced turn. The queue holds at most twenty messages per
// session, so the count cap only splits a full queue in two; the byte cap
// keeps one paste well inside what every supported composer accepts.
const (
	coalesceMaxMessages = 10
	coalesceMaxBytes    = 48 << 10
)

// batchable reports whether msg may share a turn with other queued messages.
// Only another agent's ordinary message can: the operator's own words, an
// interrupt, anything a board extension or the board itself queued, a
// relayed dialog or its clearing, a message carrying a relay attestation,
// and a message from the session that tracks sess (its instructions are the
// recipient's task, and its hook note is read on its own) are each typed in
// alone, exactly as they always were.
func (p *poller) batchable(sess store.Session, msg store.InboxMessage) bool {
	if msg.Interrupt || msg.SenderID == snippetSenderID || store.SpeaksAsOperator(msg.SenderID) ||
		store.FromSystem(msg.SenderID) {
		return false
	}
	if _, ok := store.ExtensionSender(msg.SenderID); ok {
		return false
	}
	if msg.Subject == childDialogSubject || strings.HasPrefix(msg.Subject, childDialogClearedSubject) {
		return false
	}
	if tracker := store.TrackerOf(sess); tracker != "" && tracker == msg.SenderID {
		return false
	}
	_, attested, err := p.store.AttestationFor(msg.ID)
	return err == nil && !attested
}

// gatherBatch is what rides along with head, which is about to be typed into
// sess: the batchable messages queued right behind it, oldest first, up to
// the first one that has to go in alone. Nothing is waited for. The batch is
// only what is already queued when head goes in, so the head is typed exactly
// when it would have been, and each follower goes in sooner than at the rests
// after. An empty result leaves the delivery as it always was.
func (p *poller) gatherBatch(sess store.Session, head store.InboxMessage) []store.InboxMessage {
	if !p.coalesce || !p.batchable(sess, head) {
		return nil
	}
	queued, err := p.store.QueuedMessages(sess.ID, coalesceMaxMessages+1)
	if err != nil {
		logging.Warn("could not read the queue to coalesce", "session", sess.ID, logging.Err(err))
		return nil
	}
	var batch []store.InboxMessage
	size := len(head.Body)
	for _, msg := range queued {
		if msg.ID <= head.ID {
			continue
		}
		if len(batch)+1 >= coalesceMaxMessages || size+len(msg.Body) > coalesceMaxBytes {
			break
		}
		// A claimed message is another send's, and a held or lone one keeps
		// its place: everything after it waits for it, as it does today.
		if !msg.ClaimedAt.IsZero() || !p.batchable(sess, msg) || p.turnGate(sess, msg.ID).Hold {
			break
		}
		batch = append(batch, msg)
		size += len(msg.Body)
	}
	return batch
}

// batchText is the turn a coalesced delivery types: each message in its own
// envelope and under its own seal, led by a line saying which of how many it
// is, in the order they were sent.
func (p *poller) batchText(sess store.Session, msgs []store.InboxMessage) string {
	parts := make([]string, len(msgs))
	for i, msg := range msgs {
		lead := fmt.Sprintf("[Gate Inbox: message %d of %d delivered together in this turn, oldest first.]\n",
			i+1, len(msgs))
		parts[i] = p.envelopeLed(sess, msg, lead)
	}
	return strings.Join(parts, "\n\n")
}
