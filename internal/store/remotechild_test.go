package store

import (
	"testing"
	"time"
)

func TestRemoteChildrenAreFiledPerParent(t *testing.T) {
	s := newTestStore(t)
	at := time.UnixMilli(time.Now().UnixMilli())
	for _, child := range []RemoteChild{
		{ParentID: "f00d", Host: "worker", SessionID: "beef", Name: "second", Tool: "claude", Directory: "/w/repo", CreatedAt: at.Add(time.Second)},
		{ParentID: "f00d", Host: "worker", SessionID: "abcd", Name: "first", Tool: "codex", Directory: "/w/repo", CreatedAt: at},
		{ParentID: "cafe", Host: "worker", SessionID: "dead", CreatedAt: at},
	} {
		if err := s.RecordRemoteChild(child); err != nil {
			t.Fatal(err)
		}
	}
	children, err := s.RemoteChildrenOf("f00d")
	if err != nil || len(children) != 2 {
		t.Fatalf("children = %+v, %v", children, err)
	}
	if first := children[0]; first.SessionID != "abcd" || first.Tool != "codex" || !first.CreatedAt.Equal(at) || !first.SettledAt.IsZero() {
		t.Fatalf("first child = %+v", first)
	}
	if none, err := s.RemoteChildrenOf("0000"); err != nil || len(none) != 0 {
		t.Fatalf("children of a parent with none = %+v, %v", none, err)
	}
}

func TestRemoteChildKeepsTheFirstSettleUntilCleared(t *testing.T) {
	s := newTestStore(t)
	child := RemoteChild{ParentID: "f00d", Host: "worker", SessionID: "beef", CreatedAt: time.Now()}
	if err := s.RecordRemoteChild(child); err != nil {
		t.Fatal(err)
	}
	first := time.UnixMilli(time.Now().UnixMilli())
	settledAt := func() time.Time {
		t.Helper()
		children, err := s.RemoteChildrenOf("f00d")
		if err != nil || len(children) != 1 {
			t.Fatalf("children = %+v, %v", children, err)
		}
		return children[0].SettledAt
	}
	if err := s.SettleRemoteChild(child, first); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleRemoteChild(child, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := settledAt(); !got.Equal(first) {
		t.Fatalf("settled at %v, want the first settle %v", got, first)
	}
	if err := s.SettleRemoteChild(child, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := settledAt(); !got.IsZero() {
		t.Fatalf("settled at %v after it moved again", got)
	}
}
