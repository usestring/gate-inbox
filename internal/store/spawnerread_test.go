package store

import (
	"slices"
	"testing"
	"time"
)

func queueFrom(t *testing.T, st *Store, msg InboxMessage) int64 {
	t.Helper()
	if msg.Fingerprint == "" {
		msg.Fingerprint = msg.Subject + msg.Body
	}
	id, _, err := st.Enqueue(msg, DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue %q: %v", msg.Subject, err)
	}
	return id
}

func pendingIDs(t *testing.T, st *Store, sessionID string) []int64 {
	t.Helper()
	var ids []int64
	for _, msg := range noticesFor(t, st, sessionID) {
		ids = append(ids, msg.ID)
	}
	slices.Sort(ids)
	return ids
}

// The wait race: the poller saves a child's rest with the status a parked
// wait_for_session then reads, and relays it on a later pass. Before, the
// relay still queued the notice, which was typed in as soon as the wait's
// tool call returned; the read now takes the pending relay with it.
func TestSpawnerReadTakesTheRestRelayStillPending(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "working", time.Hour)
	if err := st.ApplyDerivedStates(now, []DerivedState{{
		ID: "c1", Status: "finished",
		ChildRest: &ChildRest{ParentID: "p1", ChildName: "n-c1", Body: "n-c1 (session c1), which you spawned, has finished its turn"},
	}}); err != nil {
		t.Fatalf("ApplyDerivedStates: %v", err)
	}
	if err := st.NoteSpawnerRead(seenNow(t, st, "c1"), now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if err := st.RelayChildRests(now, true); err != nil {
		t.Fatalf("RelayChildRests: %v", err)
	}
	if got := noticesFor(t, st, "p1"); len(got) != 0 {
		t.Fatalf("queue = %+v, want nothing: the spawner's own read already showed the finish", got)
	}
}

// Without a read the relay is untouched: a parent that never looked still
// hears its child finished.
func TestRestRelayStillReachesASpawnerThatDidNotRead(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "working", time.Hour)
	if err := st.ApplyDerivedStates(now, []DerivedState{{
		ID: "c1", Status: "finished",
		ChildRest: &ChildRest{ParentID: "p1", ChildName: "n-c1", Body: "n-c1 (session c1), which you spawned, has finished its turn"},
	}}); err != nil {
		t.Fatalf("ApplyDerivedStates: %v", err)
	}
	if err := st.RelayChildRests(now, true); err != nil {
		t.Fatalf("RelayChildRests: %v", err)
	}
	if got := noticesFor(t, st, "p1"); len(got) != 1 || got[0].Subject != ChildRestSubject("c1") {
		t.Fatalf("queue = %+v, want the child's rest notice", got)
	}
}

// A read retires only the board's rest notices from that child to its
// spawner. The child's own message, even one worded like a rest notice, a
// sibling's rest, a peer's message and a notice the poller already claimed
// all stay where they were.
func TestSpawnerReadRetiresOnlyThatChildsQueuedRestNotices(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "finished", time.Hour)
	childOf(t, st, "p1", "c2", "finished", time.Hour)
	if err := st.CreateSession(sample("peer", "")); err != nil {
		t.Fatalf("peer: %v", err)
	}
	loud := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: ChildRestSubject("c1"), Body: "n-c1 (session c1), which you spawned, has finished its turn", SentAt: now})
	quiet := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: QuietChildRestSubject("c1"), Body: "n-c1 (session c1), which you spawned, has ended its turn", SentAt: now})
	// The child's own words, imitating the board: an agent message, kept.
	own := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: "report", Body: "n-c1 (session c1), which you spawned, has finished its turn. Result: done.", SentAt: now})
	// A rest subject naming another child is not c1's notice either.
	forged := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: ChildRestSubject("c2"), Body: "n-c2 has finished its turn", SentAt: now})
	sibling := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c2", SenderName: "n-c2",
		Subject: ChildRestSubject("c2"), Body: "n-c2 (session c2), which you spawned, has finished its turn", SentAt: now})
	peer := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "peer", SenderName: "n-peer",
		Subject: ChildRestSubject("peer"), Body: "peer news", SentAt: now})

	if err := st.NoteSpawnerRead(seenNow(t, st, "c1"), now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	want := []int64{own, forged, sibling, peer}
	slices.Sort(want)
	if got := pendingIDs(t, st, "p1"); !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v (loud %d and quiet %d retired)", got, want, loud, quiet)
	}
	for _, id := range []int64{loud, quiet} {
		msg, err := st.Message(id, "c1")
		if err != nil {
			t.Fatalf("Message(%d): %v", id, err)
		}
		if msg.DropReason != DropSpawnerRead {
			t.Errorf("message %d drop reason = %q, want %q", id, msg.DropReason, DropSpawnerRead)
		}
	}
}

// A claimed notice is mid-delivery: the poller owns it.
func TestSpawnerReadLeavesAClaimedRestNotice(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "c1", "finished", time.Hour)
	id := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: ChildRestSubject("c1"), Body: "n-c1 (session c1), which you spawned, has finished its turn", SentAt: now})
	if ok, err := st.ClaimMessage(id, now); err != nil || !ok {
		t.Fatalf("ClaimMessage = %v, %v", ok, err)
	}
	if err := st.NoteSpawnerRead(seenNow(t, st, "c1"), now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if got := pendingIDs(t, st, "p1"); !slices.Equal(got, []int64{id}) {
		t.Fatalf("pending = %v, want the claimed notice %d left alone", got, id)
	}
}

// A read mid-turn is progress: a notice for a later finish, or for a death,
// is news the read did not show.
func TestSpawnerReadOfAWorkingChildRetiresNothing(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	for _, state := range []string{"working", "dead", "errored"} {
		child := "c-" + state
		childOf(t, st, "p1", child, state, time.Hour)
		id := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: child, SenderName: "n-" + child,
			Subject: ChildRestSubject(child), Body: "n-" + child + " is gone", SentAt: now})
		if err := st.NoteSpawnerRead(seenNow(t, st, child), now); err != nil {
			t.Fatalf("NoteSpawnerRead: %v", err)
		}
		pending, err := st.Pending("p1", child, ChildRestSubject(child))
		if err != nil || !pending {
			t.Errorf("%s child: notice %d pending = %v, %v; want it kept", state, id, pending, err)
		}
	}
}

// Only what is queued for the child's spawner goes: the read says nothing
// about what another session was sent.
func TestSpawnerReadRetiresOnlyNoticesAddressedToTheSpawner(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	if err := st.CreateSession(sample("other", "")); err != nil {
		t.Fatalf("other: %v", err)
	}
	childOf(t, st, "p1", "c1", "finished", time.Hour)
	elsewhere := queueFrom(t, st, InboxMessage{SessionID: "other", SenderID: "c1", SenderName: "n-c1",
		Subject: ChildRestSubject("c1"), Body: "n-c1 has finished its turn", SentAt: now})
	if err := st.NoteSpawnerRead(seenNow(t, st, "c1"), now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if got := pendingIDs(t, st, "other"); !slices.Equal(got, []int64{elsewhere}) {
		t.Fatalf("pending for other = %v, want %d kept", got, elsewhere)
	}
}

// seenNow is what a spawner's read of id would report right now.
func seenNow(t *testing.T, st *Store, id string) SpawnerRead {
	t.Helper()
	sess, err := st.Get(id)
	if err != nil {
		t.Fatalf("Get %s: %v", id, err)
	}
	return SpawnerRead{ChildID: id, SpawnerID: SpawnerOf(sess), LastStatusAt: sess.LastStatusAt}
}

// A read is bound to the rest it saw. Here the spawner saw c1's first finish,
// c1 then worked and finished again before the stamp, and the notice queued
// for that second finish is news the read never showed, so it stays; so does
// everything when the read named a spawner the child no longer has.
func TestSpawnerReadOfAnEarlierRestRetiresNothing(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	if err := st.CreateSession(sample("p2", "")); err != nil {
		t.Fatalf("p2: %v", err)
	}
	childOf(t, st, "p1", "c1", "finished", time.Hour)
	stale := seenNow(t, st, "c1")
	for _, state := range []string{"working", "finished"} {
		if err := st.ApplyDerivedStates(now, []DerivedState{{ID: "c1", Status: state}}); err != nil {
			t.Fatalf("ApplyDerivedStates %s: %v", state, err)
		}
		now = now.Add(time.Second)
	}
	later := queueFrom(t, st, InboxMessage{SessionID: "p1", SenderID: "c1", SenderName: "n-c1",
		Subject: ChildRestSubject("c1"), Body: "n-c1 (session c1), which you spawned, has finished its turn", SentAt: now})
	if err := st.NoteSpawnerRead(stale, now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if got := pendingIDs(t, st, "p1"); !slices.Equal(got, []int64{later}) {
		t.Fatalf("pending = %v, want the later finish's notice %d kept", got, later)
	}
	if got := retirable(t, st, -time.Minute); got != "" {
		t.Fatalf("retirable = %q, want nothing: the read saw an earlier rest", got)
	}

	wrongSpawner := seenNow(t, st, "c1")
	wrongSpawner.SpawnerID = "p2"
	if err := st.NoteSpawnerRead(wrongSpawner, now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if got := pendingIDs(t, st, "p1"); !slices.Equal(got, []int64{later}) {
		t.Fatalf("pending = %v after a read naming another spawner, want %d kept", got, later)
	}

	if err := st.NoteSpawnerRead(seenNow(t, st, "c1"), now); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	if got := pendingIDs(t, st, "p1"); len(got) != 0 {
		t.Fatalf("pending = %v, want the current rest's notice retired by a read of it", got)
	}
}
