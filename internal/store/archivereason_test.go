package store

import "testing"

// A reason belongs to the archive it was recorded for. Restoring the session
// hides it, and archiving it again by a path that records nothing does not
// bring the old one back, so the board never names the wrong cause.
func TestArchiveReasonBelongsToItsOwnArchive(t *testing.T) {
	st := newTestStore(t)
	for _, id := range []string{"a1", "b2"} {
		if err := st.CreateSession(sample(id, "g")); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	if err := st.RecordArchiveReason([]string{"a1"}, "before any archive"); err != nil {
		t.Fatalf("RecordArchiveReason on a live row: %v", err)
	}
	if why, err := st.ArchiveReason("a1"); err != nil || why != "" {
		t.Fatalf("a live row has reason %q, %v; want none", why, err)
	}

	if _, err := st.ArchiveSession("a1"); err != nil {
		t.Fatalf("ArchiveSession: %v", err)
	}
	if err := st.RecordArchiveReason([]string{"a1", "b2"}, "archived by a test"); err != nil {
		t.Fatalf("RecordArchiveReason: %v", err)
	}
	reasons, err := st.ArchiveReasons()
	if err != nil {
		t.Fatalf("ArchiveReasons: %v", err)
	}
	if len(reasons) != 1 || reasons["a1"] != "archived by a test" {
		t.Fatalf("reasons = %v, want only a1's", reasons)
	}

	if err := st.SetArchived("a1", false); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if why, _ := st.ArchiveReason("a1"); why != "" {
		t.Fatalf("a restored row still reads reason %q", why)
	}
	if _, err := st.ArchiveSession("a1"); err != nil {
		t.Fatalf("archive again: %v", err)
	}
	if why, _ := st.ArchiveReason("a1"); why != "" {
		t.Fatalf("a second archive with no reason took the first one's: %q", why)
	}
	if err := st.RecordArchiveReason([]string{"a1"}, "archived the second time"); err != nil {
		t.Fatalf("RecordArchiveReason: %v", err)
	}
	if why, _ := st.ArchiveReason("a1"); why != "archived the second time" {
		t.Fatalf("reason = %q after the second archive", why)
	}
}
