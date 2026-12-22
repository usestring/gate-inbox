package ui

import (
	"sort"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// startMailWatch runs the watch the way the poll loop does, on its own
// connection, with the look paced at every, and stops it with the test.
func startMailWatch(t *testing.T, p *poller, every time.Duration) {
	t.Helper()
	own, err := p.store.Reopen()
	if err != nil {
		t.Fatal(err)
	}
	from, err := own.InboxNewest()
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		p.watchMail(own, from, every, stop)
		close(done)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

func takePoke(p *poller, within time.Duration) (refreshCause, bool) {
	select {
	case <-p.poke:
		return refreshCause(p.pokedBy.Swap(0)), true
	case <-time.After(within):
		return 0, false
	}
}

// A message another process queues wakes the pass at once, rather than
// waiting for the tick: the sender is a different connection to the same
// file, as send_session's MCP server is.
func TestAQueuedMessageWakesThePassBeforeTheTick(t *testing.T) {
	m, dbPath := buildModelWithStorePath(t)
	p := m.poller
	startMailWatch(t, p, 20*time.Millisecond)
	sender, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()

	if cause, woke := takePoke(p, 200*time.Millisecond); woke {
		t.Fatalf("the watch asked for a pass (%s) with nothing queued", cause)
	}

	var waits []time.Duration
	for i := range 5 {
		sent := time.Now()
		if _, _, err := sender.Enqueue(store.InboxMessage{
			SessionID: "target01", SenderID: "sender01", SenderName: "payments-fix",
			Body: "rebase on main", Fingerprint: string(rune('a' + i)), SentAt: sent,
		}, store.DefaultInboxLimits); err != nil {
			t.Fatal(err)
		}
		cause, woke := takePoke(p, 2*time.Second)
		if !woke {
			t.Fatalf("message %d: no pass asked for inside two seconds of the send", i)
		}
		if cause&causeMail == 0 {
			t.Fatalf("message %d: the pass was asked for by %s, not the mail", i, cause)
		}
		waits = append(waits, time.Since(sent))
		// The same message, still waiting, is not a second reason for a
		// pass: the tick carries it from here (#520).
		if again, woke := takePoke(p, 100*time.Millisecond); woke {
			t.Fatalf("message %d: asked for a second pass (%s) for mail it had already woken one for", i, again)
		}
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	t.Logf("send to wake: median %s, max %s (look every 20ms)", waits[len(waits)/2], waits[len(waits)-1])
}
