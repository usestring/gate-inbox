package ui

import (
	"strings"

	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// Limits on one coalesced turn. The queue holds at most twenty messages per
// session, so the count cap only splits a full queue in two; the byte cap
// keeps one paste well inside what every supported composer accepts.
const (
	coalesceMaxMessages = 10
	coalesceMaxBytes    = 48 << 10
	// coalesceReadLimit reads past a full queue, so a quiet notice anywhere
	// in it is seen.
	coalesceReadLimit = 64
)

// batchable reports whether msg may share a turn with other queued messages.
// Only another agent's ordinary message can: the operator's own words, an
// interrupt, anything a board extension or the board itself queued, a
// relayed dialog or its clearing, a message carrying a relay attestation,
// and a message from the session that tracks sess or from its parent on a
// controller board (its instructions are the recipient's task, and its hook
// note is read on its own) are each typed in alone, exactly as they always
// were.
func (p *poller) batchable(sess store.Session, msg store.InboxMessage) bool {
	if msg.Interrupt || msg.SenderID == snippetSenderID || store.SpeaksAsOperator(msg.SenderID) ||
		store.FromSystem(msg.SenderID) || store.RemoteParentSender(msg.SenderID) {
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
// the first one that has to go in alone, and any quiet notice queued for sess
// wherever it sits (see store.QuietChildRestSubject: it is never a head, so
// this is the only way it is delivered). Nothing is waited for. The batch is
// only what is already queued when head goes in, so the head is typed exactly
// when it would have been, and each follower goes in sooner than at the rests
// after. The result is in queue order and never holds head; an empty result
// leaves the delivery as it always was.
func (p *poller) gatherBatch(sess store.Session, head store.InboxMessage) []store.InboxMessage {
	if !p.coalesce || !p.batchable(sess, head) {
		return nil
	}
	queued, err := p.store.QueuedMessages(sess.ID, coalesceReadLimit)
	if err != nil {
		logging.Warn("could not read the queue to coalesce", "session", sess.ID, logging.Err(err))
		return nil
	}
	var batch []store.InboxMessage
	size := len(head.Body)
	fits := func(msg store.InboxMessage) bool {
		return len(batch)+1 < coalesceMaxMessages && size+len(msg.Body) <= coalesceMaxBytes
	}
	take := func(msg store.InboxMessage) {
		batch = append(batch, msg)
		size += len(msg.Body)
	}
	following := true
	for _, msg := range queued {
		if msg.ID == head.ID {
			continue
		}
		// A claimed message is another send's, whatever it is.
		if !msg.ClaimedAt.IsZero() {
			following = following && msg.ID < head.ID
			continue
		}
		if store.Quiet(msg.Subject) {
			if fits(msg) && p.batchable(sess, msg) && !p.turnGate(sess, msg.ID).Hold {
				take(msg)
			}
			continue
		}
		if msg.ID < head.ID || !following {
			continue
		}
		// A held or lone message keeps its place: everything after it waits
		// for it, as it does today.
		if !fits(msg) || !p.batchable(sess, msg) || p.turnGate(sess, msg.ID).Hold {
			following = false
			continue
		}
		take(msg)
	}
	return batch
}

// batchText is the turn a coalesced delivery types: each message in its own
// envelope and under its own seal, its header numbered with which of how
// many it is, in the order they were sent.
func (p *poller) batchText(sess store.Session, msgs []store.InboxMessage) string {
	msgs = dropRestsBesideReports(msgs)
	if len(msgs) == 1 {
		return p.envelope(sess, msgs[0])
	}
	parts := make([]string, len(msgs))
	for i, msg := range msgs {
		// Each message's own header gives its time, so the number says only
		// where it sits, in the header's own tag: the line it replaced cost
		// about 30 more bytes a part.
		parts[i] = p.envelopeLed(sess, msg, band.Numbered(i+1, len(msgs)))
	}
	return strings.Join(parts, "\n\n")
}

// dropRestsBesideReports leaves out a child's turn-ended notice when the same turn
// carries a message the child wrote itself. That message is what the parent
// would read_session for; the notice beside it cost a full envelope and seal
// to say the turn it came from has ended. The notice is still settled with
// the turn, so it never comes back on its own. A dead or errored child's
// notice always goes in: that is news its own last message cannot carry.
func dropRestsBesideReports(msgs []store.InboxMessage) []store.InboxMessage {
	wrote := map[string]bool{}
	for _, msg := range msgs {
		if !store.ChildRestNotice(msg.Subject) {
			wrote[msg.SenderID] = true
		}
	}
	kept := msgs[:0:0]
	for _, msg := range msgs {
		if store.ChildRestNotice(msg.Subject) && wrote[msg.SenderID] && endsATurn(msg.Body) {
			continue
		}
		kept = append(kept, msg)
	}
	return kept
}
