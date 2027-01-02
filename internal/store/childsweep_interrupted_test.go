package store

import (
	"testing"
	"time"
)

// exitedChild is a child whose pane went while its row read from: the row
// is written from first, the way a poll pass leaves it, then report, if any,
// is sent and delivered, and then the row is written dead, the way the next
// pass writes it once the pane is gone.
func exitedChild(t *testing.T, st *Store, parentID, id, from string, report ...string) {
	t.Helper()
	childOf(t, st, parentID, id, from, time.Minute)
	for _, body := range report {
		deliveredReport(t, st, parentID, id, body)
	}
	if err := st.UpdateStatus(id, "dead"); err != nil {
		t.Fatalf("UpdateStatus(%s, dead): %v", id, err)
	}
}

// deliveredReport is a message the child sent its parent, delivered.
func deliveredReport(t *testing.T, st *Store, parentID, childID, body string) {
	t.Helper()
	id, _, err := st.Enqueue(InboxMessage{
		SessionID: parentID, SenderID: childID, SenderName: "probe",
		Body: body, SentAt: time.Now(),
	}, DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.MarkDelivered(id, time.Now()); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
}

func archivableWith(t *testing.T, st *Store, window time.Duration) map[string]string {
	t.Helper()
	children, err := st.AutoArchivableChildren(time.Now().Add(-window))
	if err != nil {
		t.Fatalf("AutoArchivableChildren: %v", err)
	}
	reasons := map[string]string{}
	for _, child := range children {
		reasons[child.ID] = child.Reason
	}
	return reasons
}

// A reboot ends every pane at once, whatever its agent was doing. A child
// that had sent its parent an interim update and was still working when the
// machine went down has not reported; its update is not a final report, and
// filing it on the strength of one hid eight interrupted children on
// 2027-01-01 from the list that shows what a reboot cut off.
func TestAutoArchivableChildrenLeavesAChildCutOffMidTurn(t *testing.T) {
	for _, from := range []string{"working", "waiting", "background", "starting", "errored"} {
		t.Run(from, func(t *testing.T) {
			st := newTestStore(t)
			if err := st.CreateSession(sample("p1", "")); err != nil {
				t.Fatalf("parent: %v", err)
			}
			exitedChild(t, st, "p1", "c1", from, "interim: halfway there")
			if got := archivableWith(t, st, 30*time.Minute); len(got) != 0 {
				t.Fatalf("archivable = %v, want nothing: the child was %s when its pane went", got, from)
			}
		})
	}
}

// The poller writes a pass's statuses through ApplyDerivedStates, not
// UpdateStatus; a reboot noticed on the board's first pass back goes that way.
func TestAutoArchivableChildrenLeavesAChildCutOffMidTurnThroughAPollPass(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("p1", "")); err != nil {
		t.Fatalf("parent: %v", err)
	}
	childOf(t, st, "p1", "c1", "working", time.Minute)
	deliveredReport(t, st, "p1", "c1", "interim: halfway there")
	if err := st.ApplyDerivedStates(time.Now(), []DerivedState{{ID: "c1", Status: "dead"}}); err != nil {
		t.Fatalf("ApplyDerivedStates: %v", err)
	}
	if got := archivableWith(t, st, 30*time.Minute); len(got) != 0 {
		t.Fatalf("archivable = %v, want nothing: the child was working when its pane went", got)
	}
}

// A child that reported, came to rest and then exited is finished business,
// through either writer, and acknowledging the rest first changes nothing.
func TestAutoArchivableChildrenTakesAChildThatExitedAtRestAfterItsReport(t *testing.T) {
	for _, from := range []string{"finished", "idle"} {
		t.Run(from, func(t *testing.T) {
			st := newTestStore(t)
			if err := st.CreateSession(sample("p1", "")); err != nil {
				t.Fatalf("parent: %v", err)
			}
			childOf(t, st, "p1", "c1", "working", time.Minute)
			deliveredReport(t, st, "p1", "c1", "done: the answer is 42")
			if err := st.ApplyDerivedStates(time.Now(), []DerivedState{{ID: "c1", Status: from}}); err != nil {
				t.Fatalf("ApplyDerivedStates(%s): %v", from, err)
			}
			if err := st.ApplyDerivedStates(time.Now(), []DerivedState{{ID: "c1", Status: "dead"}}); err != nil {
				t.Fatalf("ApplyDerivedStates(dead): %v", err)
			}
			if got := archivableWith(t, st, 30*time.Minute); got["c1"] != ArchiveReasonReported {
				t.Fatalf("archivable = %v, want c1 filed on its report", got)
			}
		})
	}
}

// A kill from the CLI writes the row dead through MarkKilled. A child at
// rest there is filed on its report as before.
func TestAutoArchivableChildrenTakesAKilledChildThatWasAtRest(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("p1", "")); err != nil {
		t.Fatalf("parent: %v", err)
	}
	childOf(t, st, "p1", "c1", "finished", time.Minute)
	deliveredReport(t, st, "p1", "c1", "done: the answer is 42")
	if _, err := st.MarkKilled("c1"); err != nil {
		t.Fatalf("MarkKilled: %v", err)
	}
	if got := archivableWith(t, st, 30*time.Minute); got["c1"] != ArchiveReasonReported {
		t.Fatalf("archivable = %v, want c1 filed on its report", got)
	}
}

// The window still files an interrupted child nobody revived: it is dead,
// and the archive keeps it restorable. Only the report is no evidence.
func TestAutoArchivableChildrenFilesAnInterruptedChildOnTheWindow(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("p1", "")); err != nil {
		t.Fatalf("parent: %v", err)
	}
	exitedChild(t, st, "p1", "c1", "working", "interim: halfway there")
	if got := archivableWith(t, st, -time.Minute); got["c1"] != ArchiveReasonWindow {
		t.Fatalf("archivable = %v, want c1 filed on the window", got)
	}
}

// At rest in one life says nothing about the next. A child that exited at
// rest, was revived, and was then cut off mid-turn by a write that does not
// record a rest -- an older build's, say -- has not reported in this life.
func TestAutoArchivableChildrenIgnoresARestFromAnEarlierLife(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("p1", "")); err != nil {
		t.Fatalf("parent: %v", err)
	}
	exitedChild(t, st, "p1", "c1", "finished")
	if err := st.SetAgentLaunchedAt("c1", time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetAgentLaunchedAt: %v", err)
	}
	// An older build's writes, naming only the columns it knows.
	if _, err := st.db.Exec(`UPDATE sessions SET status = 'working' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	report, _, err := st.Enqueue(InboxMessage{
		SessionID: "p1", SenderID: "c1", SenderName: "probe",
		Body: "interim: second life", SentAt: time.Now().Add(2 * time.Second),
	}, DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.MarkDelivered(report, time.Now()); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE sessions SET status = 'dead' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	if got := archivableWith(t, st, 30*time.Minute); len(got) != 0 {
		t.Fatalf("archivable = %v, want nothing: this life was never seen at rest", got)
	}
}
