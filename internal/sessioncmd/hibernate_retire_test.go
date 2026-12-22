package sessioncmd

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Hibernation's grace is shorter than the finished-child sweep's, so a child
// usually goes to sleep before its spawner has taken its finish in. The
// hibernation has to keep the rest it ended, or the child reads dead from
// then on and nothing ever files it.
func TestHibernationLeavesAFinishedChildRetirableOnceItsSpawnerTookItIn(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	kid := childRow(t, h, store.Session{ID: "kid00001", Name: "kid", Tool: "stoppable", ParentID: h.caller.ID}, true)
	rested := time.Now().Add(-4 * time.Hour)
	if err := h.store.ApplyDerivedStates(rested, []store.DerivedState{{ID: kid.ID, Status: status.Finished}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.HibernateIdle(3*time.Hour, false); err != nil {
		t.Fatalf("HibernateIdle: %v", err)
	}
	if h.driver.Exists(kid.ID) || !slices.Contains(hibernated(t, h), kid.ID) {
		t.Fatalf("the finished child was not hibernated: alive=%v set=%v", h.driver.Exists(kid.ID), hibernated(t, h))
	}
	retirable := func() []store.RetirableChild {
		t.Helper()
		children, err := h.store.RetirableChildren(time.Now())
		if err != nil {
			t.Fatalf("RetirableChildren: %v", err)
		}
		return children
	}
	if got := retirable(); len(got) != 0 {
		t.Fatalf("retirable before the spawner took the finish in = %+v", got)
	}

	notice, _, err := h.store.Enqueue(store.InboxMessage{
		SessionID: h.caller.ID, SenderID: kid.ID, SenderName: kid.Name,
		Body: "kid has finished its turn.", Subject: store.ChildRestSubject(kid.ID),
		SentAt: rested.Add(time.Minute),
	}, store.DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := h.store.MarkDelivered(notice, time.Now()); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	got := retirable()
	if len(got) != 1 || got[0].ID != kid.ID || !got[0].Hibernated {
		t.Fatalf("retirable = %+v, want the hibernated child", got)
	}
}
