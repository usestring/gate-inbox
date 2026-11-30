package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func quietPoller(t *testing.T) (*poller, *store.Store, store.Session, store.Session) {
	t.Helper()
	p, st := pollerWithStore(t)
	p.coalesce, p.quietBackground = true, true
	parent := seedSession(t, st, store.Session{ID: "parent01", Name: "coordinator", Status: status.Idle})
	child := seedSession(t, st, store.Session{ID: "child001", Name: "worker", ParentID: parent.ID, Status: status.Working})
	return p, st, parent, child
}

func parentHead(t *testing.T, st *store.Store, parentID string) (store.InboxMessage, bool) {
	t.Helper()
	heads, err := st.HeadMessages()
	if err != nil {
		t.Fatal(err)
	}
	head, ok := heads[parentID]
	return head, ok
}

// A background rest is queued, but as no head: it wakes nobody.
func TestABackgroundRestDoesNotWakeTheParent(t *testing.T) {
	p, st, parent, child := quietPoller(t)
	if err := p.relayChildRest(child, status.Background); err != nil {
		t.Fatal(err)
	}
	if head, ok := parentHead(t, st, parent.ID); ok {
		t.Fatalf("a background rest is the parent's head and would wake it: %+v", head)
	}
	queued := queued(t, st, parent.ID)
	if len(queued) != 1 || !store.Quiet(queued[0].Subject) ||
		!strings.Contains(queued[0].Body, "background work still running") {
		t.Fatalf("queue = %+v; want the background notice, quiet", queued)
	}
}

// The quiet notice goes in with the parent's next delivery, in queue order.
func TestABackgroundRestRidesWithTheNextDelivery(t *testing.T) {
	p, st, parent, child := quietPoller(t)
	if err := p.relayChildRest(child, status.Background); err != nil {
		t.Fatal(err)
	}
	body := "PR is up"
	if _, _, err := st.Enqueue(store.InboxMessage{SessionID: parent.ID, SenderID: "sibling1", SenderName: "other",
		Body: body, Fingerprint: textfmt.Fingerprint(body), SentAt: time.Now()}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	head, ok := parentHead(t, st, parent.ID)
	if !ok || head.Body != body {
		t.Fatalf("head = %+v, want the sibling's message", head)
	}
	batch := p.gatherBatch(parent, head)
	if len(batch) != 1 || batch[0].SenderID != child.ID || !store.Quiet(batch[0].Subject) {
		t.Fatalf("batch = %+v; want the quiet notice riding along", batch)
	}
	// Not when the head goes in alone: it waits for the next delivery.
	p.coalesce = false
	if batch := p.gatherBatch(parent, head); len(batch) != 0 {
		t.Fatalf("coalescing off still batched %+v", batch)
	}
}

// Finished, errored and dead still wake the parent, and replace a quiet
// notice from the same child rather than sitting beside it.
func TestALouderRestReplacesTheQuietNoticeAndWakes(t *testing.T) {
	for _, tc := range []struct{ status, says string }{
		{status.Finished, "has finished its turn"},
		{status.Errored, "has stopped with an error"},
		{status.Dead, "is gone"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			p, st, parent, child := quietPoller(t)
			if err := p.relayChildRest(child, status.Background); err != nil {
				t.Fatal(err)
			}
			if err := p.relayChildRest(child, tc.status); err != nil {
				t.Fatal(err)
			}
			head, ok := parentHead(t, st, parent.ID)
			if !ok || !strings.Contains(head.Body, tc.says) || store.Quiet(head.Subject) {
				t.Fatalf("head = %+v, ok %v; want the %s notice waking the parent", head, ok, tc.status)
			}
			if queued := queued(t, st, parent.ID); len(queued) != 1 {
				t.Fatalf("queue = %+v; want the current notice only", queued)
			}
		})
	}
}

// A louder notice still queued is replaced by the background one, as before:
// the parent is woken for it anyway, and reads the current state.
func TestABackgroundRestReplacesALoudNoticeStillQueued(t *testing.T) {
	p, st, parent, child := quietPoller(t)
	if err := p.relayChildRest(child, status.Finished); err != nil {
		t.Fatal(err)
	}
	child.Status = status.Working
	if err := p.relayChildRest(child, status.Background); err != nil {
		t.Fatal(err)
	}
	head, ok := parentHead(t, st, parent.ID)
	if !ok || !strings.Contains(head.Body, "background work still running") || store.Quiet(head.Subject) {
		t.Fatalf("head = %+v, ok %v; want the background notice in the queued notice's place", head, ok)
	}
	if queued := queued(t, st, parent.ID); len(queued) != 1 {
		t.Fatalf("queue = %+v; want one notice", queued)
	}
}

// With coalescing off nothing would carry a quiet notice, so none is queued;
// with the key off the notice wakes the parent as it always did.
func TestBackgroundRestSwitches(t *testing.T) {
	p, st, parent, child := quietPoller(t)
	p.coalesce = false
	if err := p.relayChildRest(child, status.Background); err != nil {
		t.Fatal(err)
	}
	if queued := queued(t, st, parent.ID); len(queued) != 0 {
		t.Fatalf("queue = %+v with coalescing off; want nothing", queued)
	}
	p.coalesce, p.quietBackground = true, false
	if err := p.relayChildRest(child, status.Background); err != nil {
		t.Fatal(err)
	}
	if head, ok := parentHead(t, st, parent.ID); !ok || store.Quiet(head.Subject) {
		t.Fatalf("head = %+v, ok %v; want the background notice waking the parent", head, ok)
	}
}
