package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// A message queued by another process -- send_session in a session's MCP
// server, `gate-inbox sessions send`, a hook -- reaches the board only
// through the store, and only a pass delivers it. Before this watch the pass
// that found it was the next tick's, so a message to an agent at rest waited
// for a tick it had no part in: on the operator's board, half of them waited
// 1.5 seconds between being queued and being claimed, and one in ten waited
// 2.2 seconds, against the tenth of a second the typing itself takes.
//
// The watch reads the store a few times a second and asks for a pass when
// a new message is waiting. The read is one indexed range over the rowids
// past the last one it saw, so an idle board pays a few microseconds per
// look, and it runs on a connection of its own, so it never queues the
// pass's queries behind it.
//
// It asks once per message that arrives, never for one that is already
// waiting: a message whose recipient is busy stays queued for the passes the
// tick brings, which is what keeps one held message from running passes back
// to back (#520).

// mailWakeEvery paces the look. A var so a test can shorten it.
var mailWakeEvery = 150 * time.Millisecond

// startMailWake starts the watch on its own connection. A board that cannot
// open one delivers on the tick, as it did before.
func (p *poller) startMailWake() {
	own, err := p.store.Reopen()
	if err != nil {
		logging.Warn("queued messages wait for the tick: no connection of our own", "err", err)
		return
	}
	from, err := own.InboxNewest()
	if err != nil {
		logging.Warn("queued messages wait for the tick: read the inbox", "err", err)
		own.Close()
		return
	}
	go p.watchMail(own, from, mailWakeEvery, nil)
}

// watchMail asks for a pass each time a look finds a message queued since the
// last one that is still waiting to go out. It returns when stop closes, and
// closes st.
func (p *poller) watchMail(st *store.Store, from int64, every time.Duration, stop <-chan struct{}) {
	defer st.Close()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	seen := from
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		newest, waiting, err := st.InboxSince(seen)
		if err != nil {
			// The tick still delivers; a failed look costs this message its
			// head start and nothing else.
			continue
		}
		seen = newest
		if waiting {
			p.requestRefresh(causeMail)
		}
	}
}
