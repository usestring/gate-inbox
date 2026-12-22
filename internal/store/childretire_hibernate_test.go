package store

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
)

// hibernateChild ends id the way hibernation does: into the hibernated set,
// the end recorded while the row still reads its rest, then dead.
func hibernateChild(t *testing.T, st *Store, id string) {
	t.Helper()
	sess, err := st.Get(id)
	if err != nil {
		t.Fatalf("Get %s: %v", id, err)
	}
	if err := st.AddHibernated([]string{id}); err != nil {
		t.Fatalf("AddHibernated: %v", err)
	}
	if err := st.RecordEnd(sess, EndHibernated); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	if err := st.UpdateStatus(id, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
}

func retirableHibernated(t *testing.T, st *Store, grace time.Duration) map[string]bool {
	t.Helper()
	children, err := st.RetirableChildren(time.Now().Add(-grace))
	if err != nil {
		t.Fatalf("RetirableChildren: %v", err)
	}
	out := make(map[string]bool, len(children))
	for _, child := range children {
		out[child.ID] = child.Hibernated
	}
	return out
}

// Hibernation's grace is shorter than the retire grace, so a finished child
// is usually asleep before it can be retired. Its finish is still over once
// the spawner took it in, before the hibernation or after it.
func TestRetirableChildrenTakesAHibernatedChildWhoseFinishWasTakenIn(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "before", "finished", time.Hour)
	restNotice(t, st, "p1", "before", now.Add(-59*time.Minute), now.Add(-58*time.Minute))
	hibernateChild(t, st, "before")
	childOf(t, st, "p1", "after", "finished", time.Hour)
	hibernateChild(t, st, "after")
	restNotice(t, st, "p1", "after", now.Add(-59*time.Minute), now.Add(-20*time.Minute))
	childOf(t, st, "p1", "unheard", "idle", time.Hour)
	childOf(t, st, "p1", "seen", "finished", time.Hour)
	if err := st.NoteSpawnerRead(seenNow(t, st, "seen"), now.Add(-50*time.Minute)); err != nil {
		t.Fatalf("NoteSpawnerRead: %v", err)
	}
	hibernateChild(t, st, "seen")
	childOf(t, st, "p1", "awake", "finished", time.Hour)
	restNotice(t, st, "p1", "awake", now.Add(-59*time.Minute), now.Add(-58*time.Minute))

	got := retirableHibernated(t, st, 10*time.Minute)
	for id, want := range map[string]bool{"before": true, "after": true, "seen": true, "awake": false} {
		hibernated, ok := got[id]
		if !ok {
			t.Errorf("%s is not retirable, want it retired", id)
			continue
		}
		if hibernated != want {
			t.Errorf("%s Hibernated = %v, want %v", id, hibernated, want)
		}
	}
	if _, ok := got["unheard"]; ok {
		t.Error("an idle child nobody took in is retirable")
	}
}

// Hibernation does not change what counts as taken in: a notice still queued,
// one from an earlier turn, or a recent absorption inside the grace leaves the
// sleeping child where it is.
func TestRetirableChildrenLeavesAHibernatedChildNobodyTookIn(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	childOf(t, st, "p1", "queued", "finished", time.Hour)
	restNotice(t, st, "p1", "queued", now.Add(-59*time.Minute), time.Time{})
	hibernateChild(t, st, "queued")
	childOf(t, st, "p1", "stale", "finished", time.Hour)
	restNotice(t, st, "p1", "stale", now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	hibernateChild(t, st, "stale")
	childOf(t, st, "p1", "recent", "finished", time.Hour)
	hibernateChild(t, st, "recent")
	restNotice(t, st, "p1", "recent", now.Add(-59*time.Minute), now.Add(-time.Minute))
	childOf(t, st, "p1", "silent", "finished", time.Hour)
	hibernateChild(t, st, "silent")
	if got := retirable(t, st, 10*time.Minute); got != "" {
		t.Fatalf("retirable = %q, want no hibernated child its parent has not taken in", got)
	}
}

// What made the hibernated case safe to file is a rest its spawner took in,
// on the agent the row holds now, still asleep. A child ended mid-turn, one
// park holds, one that woke, one a kill ended, and one with a follow-up typed
// in after its rest all fail that, whatever its notices say.
func TestRetirableChildrenLeavesAHibernatedChildThatWasNotAtRest(t *testing.T) {
	st := withParent(t)
	now := time.Now()
	takenIn := func(id string) {
		t.Helper()
		restNotice(t, st, "p1", id, now.Add(-59*time.Minute), now.Add(-58*time.Minute))
	}

	childOf(t, st, "p1", "midturn", "working", time.Hour)
	takenIn("midturn")
	hibernateChild(t, st, "midturn")

	childOf(t, st, "p1", "parked", "finished", time.Hour)
	takenIn("parked")
	hibernateChild(t, st, "parked")
	if err := st.SetParked([]string{"parked"}); err != nil {
		t.Fatalf("SetParked: %v", err)
	}

	childOf(t, st, "p1", "unset", "finished", time.Hour)
	takenIn("unset")
	hibernateChild(t, st, "unset")
	if err := st.RemoveHibernated([]string{"unset"}); err != nil {
		t.Fatalf("RemoveHibernated: %v", err)
	}

	childOf(t, st, "p1", "relaunched", "finished", time.Hour)
	takenIn("relaunched")
	hibernateChild(t, st, "relaunched")
	if err := st.SetAgentLaunchedAt("relaunched", now.Add(-5*time.Minute)); err != nil {
		t.Fatalf("SetAgentLaunchedAt: %v", err)
	}

	childOf(t, st, "p1", "killed", "finished", time.Hour)
	takenIn("killed")
	killed, err := st.Get("killed")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := st.RecordEnd(killed, EndKilled); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	if err := st.UpdateStatus("killed", status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	childOf(t, st, "p1", "followed", "finished", time.Hour)
	takenIn("followed")
	followUp, _, err := st.Enqueue(InboxMessage{
		SessionID: "followed", SenderID: "p1", SenderName: "n-p1",
		Body: "one more thing", SentAt: now.Add(-40 * time.Minute),
	}, DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.MarkDelivered(followUp, now.Add(-40*time.Minute)); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	hibernateChild(t, st, "followed")

	if got := retirable(t, st, 10*time.Minute); got != "" {
		t.Fatalf("retirable = %q, want no hibernated child that was not at rest and asleep", got)
	}
}

// The rest is read off the stored row when the end is recorded, so a row that
// went back to work after the caller read it keeps none.
func TestRecordEndKeepsTheRestOnlyOfARowAtRest(t *testing.T) {
	st := withParent(t)
	childOf(t, st, "p1", "c1", "finished", time.Hour)
	rested := func() int64 {
		t.Helper()
		var at int64
		if err := st.db.QueryRow(`SELECT rested_at FROM session_ends WHERE session_id = 'c1'`).Scan(&at); err != nil {
			t.Fatalf("read rested_at: %v", err)
		}
		return at
	}
	before, err := st.Get("c1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := st.RecordEnd(before, EndHibernated); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	if got, want := rested(), encodeTime(before.LastStatusAt); got != want {
		t.Fatalf("rested_at = %d, want the finish at %d", got, want)
	}
	if err := st.UpdateStatus("c1", status.Working); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if err := st.RecordEnd(before, EndHibernated); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	if got := rested(); got != 0 {
		t.Fatalf("rested_at = %d for a row back at work, want 0", got)
	}
}
