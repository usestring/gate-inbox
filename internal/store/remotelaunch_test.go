package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRemoteLaunchNamesTheParentOnlyForWhatItRecorded(t *testing.T) {
	s := newTestStore(t)
	if parent, err := s.RemoteParentOf("abcd"); err != nil || parent != "" {
		t.Fatalf("parent of an unrecorded session = %q, %v", parent, err)
	}
	at := time.UnixMilli(time.Now().UnixMilli())
	for _, launch := range []RemoteLaunch{
		{SessionID: "abcd", Grant: "mac", ParentID: "f00d", ParentName: "planner", CreatedAt: at},
		{SessionID: "beef", Grant: "mac", CreatedAt: at},
	} {
		if err := s.RecordRemoteLaunch(launch); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, err := s.RemoteLaunchOf("abcd"); err != nil || !ok || got.Grant != "mac" || got.ParentName != "planner" || !got.CreatedAt.Equal(at) {
		t.Fatalf("launch = %+v, %v, %v", got, ok, err)
	}
	if parent, err := s.RemoteParentOf("abcd"); err != nil || parent != "remote/mac/f00d" || !RemoteParentSender(parent) {
		t.Fatalf("parent = %q, %v", parent, err)
	}
	// The operator's launch from the controller's board has no parent to
	// speak for it.
	if parent, err := s.RemoteParentOf("beef"); err != nil || parent != "" {
		t.Fatalf("parent of an operator's launch = %q, %v", parent, err)
	}
	if err := s.ForgetRemoteLaunch("abcd"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.RemoteLaunchOf("abcd"); err != nil || ok {
		t.Fatalf("a forgotten launch is still recorded: %v, %v", ok, err)
	}
}

// A worker the controller asks before its board has run a build that knows
// the table opens its store read-only and finds none.
func TestRemoteLaunchOfReadsAStoreThatPredatesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE remote_launches`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, ok, err := ro.RemoteLaunchOf("abcd"); err != nil || ok {
		t.Fatalf("read of a store with no table = %v, %v", ok, err)
	}
}
