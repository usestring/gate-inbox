package store

import "testing"

// A session's provider is kept, so a revive, an unpark and a replacement
// come back on it.
func TestProviderSurvivesTheRow(t *testing.T) {
	s := newTestStore(t)
	sess := Session{ID: "prov0001", Name: "routed", Tool: "claude", Cwd: "/tmp", Status: "idle", Provider: "proxy", Model: "claude-opus-5-5"}
	if err := s.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(sess.ID)
	if err != nil || got.Provider != "proxy" {
		t.Fatalf("Get = %q, %v", got.Provider, err)
	}
	list, err := s.ListSessions(false)
	if err != nil || len(list) != 1 || list[0].Provider != "proxy" {
		t.Fatalf("ListSessions = %+v, %v", list, err)
	}
	fresh := got
	fresh.ID = "prov0002"
	if _, err := s.ReplaceSession(fresh, sess.ID, "", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if replaced, err := s.Get(fresh.ID); err != nil || replaced.Provider != "proxy" {
		t.Fatalf("the replacement's provider = %q, %v", replaced.Provider, err)
	}
}
