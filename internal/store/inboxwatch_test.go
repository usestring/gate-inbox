package store

import (
	"testing"
	"time"
)

// A watch asks whether anything queued since its last look still has to go
// out. A message delivered before the look is no reason for a pass, and a
// look that finds nothing new keeps the watch where it was.
func TestInboxSinceReportsOnlyNewWaitingMail(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()

	start, err := st.InboxNewest()
	if err != nil || start != 0 {
		t.Fatalf("InboxNewest on an empty inbox = %d, %v; want 0", start, err)
	}
	if newest, waiting, err := st.InboxSince(start); err != nil || newest != start || waiting {
		t.Fatalf("InboxSince with nothing queued = %d, %v, %v; want %d, false", newest, waiting, err, start)
	}

	first, _, err := st.Enqueue(message("rebase on main", now), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	newest, waiting, err := st.InboxSince(start)
	if err != nil || newest != first || !waiting {
		t.Fatalf("InboxSince after a send = %d, %v, %v; want %d, true", newest, waiting, err, first)
	}
	if again, waiting, err := st.InboxSince(newest); err != nil || again != newest || waiting {
		t.Fatalf("InboxSince past the send = %d, %v, %v; want %d, false: a message already seen asks again", again, waiting, err, newest)
	}

	second, _, err := st.Enqueue(message("and run the tests", now), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDelivered(second, now); err != nil {
		t.Fatal(err)
	}
	if got, waiting, err := st.InboxSince(newest); err != nil || got != second || waiting {
		t.Fatalf("InboxSince over a delivered message = %d, %v, %v; want %d, false", got, waiting, err, second)
	}
	if top, err := st.InboxNewest(); err != nil || top != second {
		t.Fatalf("InboxNewest = %d, %v; want %d", top, err, second)
	}
}
