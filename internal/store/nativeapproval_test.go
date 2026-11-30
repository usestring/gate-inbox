package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestNativeApprovalVersionsTrackObservedChanges(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "approval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const id = "sample01"
	if err := s.CreateSession(Session{ID: id, Tool: "codex"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	observe := func(signature, absence string, offset time.Duration) string {
		t.Helper()
		version, err := s.ObserveNativeApproval(id, signature, absence, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	check := func(version, state string) {
		t.Helper()
		got, err := s.NativeApproval(id, version)
		if err != nil || got.State != state || state != NativeApprovalLive && got.Evidence == "" {
			t.Fatalf("approval %s = %+v, %v, want %s with evidence", version, got, err, state)
		}
	}

	a := observe("first screen", "", 0)
	if a == "" || observe("first screen", "", time.Second) != a {
		t.Fatal("a stable screen lost its reference")
	}
	if observe("older screen", "", time.Millisecond) != "" {
		t.Fatal("an out-of-order capture created a version")
	}
	check(a, NativeApprovalLive)
	b := observe("second screen", "", 2*time.Second)
	check(a, NativeApprovalExpired)
	if b == "" || b == a {
		t.Fatal("a changed screen kept the old reference")
	}
	observe("", "", 3*time.Second)
	check(b, NativeApprovalLive)
	observe("", "the live pane moved on", 4*time.Second)
	check(b, NativeApprovalCleared)
	c := observe("second screen", "", 5*time.Second)
	if c == "" || c == b {
		t.Fatal("a repeated screen resurrected the cleared reference")
	}
	if err := s.MarkNativeApprovalAnswered(id, c); err != nil {
		t.Fatal(err)
	}
	check(c, NativeApprovalAnswered)
}
