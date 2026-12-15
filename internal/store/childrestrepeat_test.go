package store

import (
	"testing"
	"time"
)

// finishTurn moves child c1 of p1 through one turn ending in finished at at,
// and runs the relay pass that follows.
func finishTurn(t *testing.T, st *Store, at time.Time) {
	t.Helper()
	if err := st.ApplyDerivedStates(at.Add(-time.Second), []DerivedState{{ID: "c1", Status: "working"}}); err != nil {
		t.Fatalf("ApplyDerivedStates working: %v", err)
	}
	if err := st.ApplyDerivedStates(at, []DerivedState{{
		ID: "c1", Status: "finished",
		ChildRest: &ChildRest{ParentID: "p1", ChildName: "n-c1", Body: "n-c1 (session c1), which you spawned, has finished its turn"},
	}}); err != nil {
		t.Fatalf("ApplyDerivedStates finished: %v", err)
	}
	if err := st.RelayChildRests(at, true); err != nil {
		t.Fatalf("RelayChildRests: %v", err)
	}
}

// A parent driving its child turn by turn hears each turn end. The notice's
// text is the same every time, and the inbox's ten-minute fingerprint window
// used to take the second one for a repeat of the first and drop it: on
// 2026-12-15, 54 of 64 turn ends no parent heard about came within ten
// minutes of an identical notice the parent had already been shown.
func TestASecondTurnEndWithinTheDedupeWindowStillReachesTheParent(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "idle", time.Hour)

	finishTurn(t, st, now)
	first := noticesFor(t, st, "p1")
	if len(first) != 1 {
		t.Fatalf("after the first turn queue = %+v, want one rest notice", first)
	}
	if err := st.MarkDelivered(first[0].ID, now.Add(time.Second)); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}

	finishTurn(t, st, now.Add(4*time.Minute))
	second := noticesFor(t, st, "p1")
	if len(second) != 1 || second[0].Subject != ChildRestSubject("c1") || second[0].ID == first[0].ID {
		t.Fatalf("after the second turn queue = %+v, want a new rest notice", second)
	}
}

// Two turn ends while the parent has not yet been shown the first still make
// one notice: the newer replaces the queued one rather than joining it.
func TestTurnEndsBeforeDeliveryStillCollapseIntoOneNotice(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "idle", time.Hour)

	finishTurn(t, st, now)
	finishTurn(t, st, now.Add(time.Minute))
	if got := noticesFor(t, st, "p1"); len(got) != 1 {
		t.Fatalf("queue = %+v, want the one latest rest notice", got)
	}
}
