package store

import (
	"slices"
	"testing"
	"time"
)

// The board words what a session's own dialog holds back from its children
// (internal/ui/heldmail.go), so the split has to name a child the way every
// other ownership question does: by TrackerOf, read off the sender's row.
func TestQueuedCountsSplitsWhatTheRecipientsChildrenSent(t *testing.T) {
	st := newTestStore(t)
	for _, sess := range []Session{
		{ID: "target01", Name: "parent", Tool: "claude", Cwd: "/tmp", Status: "waiting"},
		{ID: "other01", Name: "other", Tool: "claude", Cwd: "/tmp", Status: "idle"},
		{ID: "kid01", Name: "kid", Tool: "claude", Cwd: "/tmp", Status: "waiting", ParentID: "target01", SpawnedBy: "target01"},
		// Filed before spawned_by existed: parent_id is the owner.
		{ID: "legacy01", Name: "legacy", Tool: "claude", Cwd: "/tmp", Status: "idle", ParentID: "target01"},
		{ID: "gone01", Name: "gone", Tool: "claude", Cwd: "/tmp", Status: "idle", ParentID: "target01", SpawnedBy: "target01"},
		// Drawn under target01 but spawned by kid01, so kid01's to follow.
		{ID: "grand01", Name: "grand", Tool: "claude", Cwd: "/tmp", Status: "idle", ParentID: "target01", SpawnedBy: "kid01"},
		// Detached: target01 made it and does not follow it.
		{ID: "det01", Name: "detached", Tool: "claude", Cwd: "/tmp", Status: "idle", SpawnedBy: "target01"},
	} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatalf("CreateSession %s: %v", sess.ID, err)
		}
	}
	// A child that reported and was archived is still the one who reported.
	if err := st.SetArchived("gone01", true); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}
	now := time.Now()
	send := func(to, from, subject, body string) {
		t.Helper()
		msg := InboxMessage{SessionID: to, SenderID: from, SenderName: from, Subject: subject, Body: body, Fingerprint: body, SentAt: now}
		if _, _, err := st.Enqueue(msg, DefaultInboxLimits); err != nil {
			t.Fatalf("Enqueue %s -> %s: %v", from, to, err)
		}
	}
	send("target01", "kid01", ChildDialogSubject, "kid01 is waiting on a dialog")
	send("target01", "kid01", "", "kid01 report")
	send("target01", "kid01", QuietChildRestSubject("kid01"), "kid01 rested with work running")
	send("target01", "legacy01", ChildRestSubject("legacy01"), "legacy01 came to rest")
	send("target01", "gone01", "", "gone01 final report")
	send("target01", "grand01", "", "grand01 report")
	send("target01", "det01", "", "det01 report")
	send("target01", HumanSenderID, "", "operator note")
	send("other01", "kid01", "", "kid01 to a stranger")

	counts, err := st.QueuedCounts()
	if err != nil {
		t.Fatalf("QueuedCounts: %v", err)
	}
	got := counts["target01"]
	if got.Total != 8 {
		t.Fatalf("Total = %d want 8 (the badge counts everything, quiet rests too): %+v", got.Total, got)
	}
	if !slices.Equal(got.ChildDialogs, []string{"kid01"}) {
		t.Fatalf("ChildDialogs = %v want [kid01]", got.ChildDialogs)
	}
	if got.ChildReports != 3 {
		t.Fatalf("ChildReports = %d want 3 (kid01, legacy01, archived gone01; not the quiet rest): %+v", got.ChildReports, got)
	}
	if got.Others != 3 {
		t.Fatalf("Others = %d want 3 (grandchild, detached spawn, operator): %+v", got.Others, got)
	}
	if other := counts["other01"]; other.Total != 1 || other.Others != 1 || other.ChildReports != 0 || len(other.ChildDialogs) != 0 {
		t.Fatalf("a message from someone else's child counted as the recipient's: %+v", other)
	}
}
