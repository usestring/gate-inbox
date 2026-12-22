package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

// countDelivery puts a delivered message, and any followers typed in with
// it, in the token ledger. A paste that did not land (err) is not counted,
// and the ledger write is queued, never waited on.
func (p *poller) countDelivery(err error, sess store.Session, text string, head store.InboxMessage, followers []store.InboxMessage) {
	if err != nil {
		return
	}
	msgs := append([]store.InboxMessage{head}, followers...)
	tokentelemetry.With(p.store).Delivered(sess, text, msgs, time.Now())
}
