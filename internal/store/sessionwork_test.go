package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// Attached work survives the store being closed and reopened, a republish under the same id
// replaces the address and title in place, and the rows go with the session.
func TestSessionWorkPersistsReplacesOnReattachAndGoesWithTheSession(t *testing.T) {
	path := filepath.Join(tmuxtest.ScratchDir(t), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(Session{ID: "s1", Name: "one", Tool: "claude", Cwd: "/repo", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	if err := st.AttachSessionWork("s1", []SessionWork{
		{Source: "pages", Kind: "artifact", ID: "p1", URL: "https://pages.example.test/p1", Title: "Draft"},
		{Source: "", Kind: "artifact", ID: "https://claude.ai/artifact/A1", URL: "https://claude.ai/artifact/A1"},
		{Source: "pages", Kind: "artifact", ID: "", URL: "https://pages.example.test/none"},
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	later := now.Add(time.Hour)
	if err := st.AttachSessionWork("s1", []SessionWork{
		{Source: "pages", Kind: "artifact", ID: "p1", URL: "https://pages.example.test/p1?v=2", Title: "Final"},
	}, later); err != nil {
		t.Fatal(err)
	}
	got, err := st.SessionWorkItems("s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v, want the two items with an id", got)
	}
	// Both were first seen at the same instant, so the order falls to source: the board's first.
	if got[0].Source != "" || got[0].URL != "https://claude.ai/artifact/A1" {
		t.Errorf("first = %+v", got[0])
	}
	page := got[1]
	if page.URL != "https://pages.example.test/p1?v=2" || page.Title != "Final" {
		t.Errorf("a republish did not replace the page: %+v", page)
	}
	if !page.FirstSeen.Equal(now) || !page.UpdatedAt.Equal(later) {
		t.Errorf("first seen %v, updated %v; want %v, %v", page.FirstSeen, page.UpdatedAt, now, later)
	}
	if none, _ := st.SessionWorkItems("other"); len(none) != 0 {
		t.Errorf("another session sees %+v", none)
	}

	// A migration's new row inherits the work.
	if err := st.CreateSession(Session{ID: "s2", Name: "two", Tool: "claude", Cwd: "/repo", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteMigration("s1", "s2"); err != nil {
		t.Fatal(err)
	}
	if moved, _ := st.SessionWorkItems("s2"); len(moved) != 2 {
		t.Errorf("the migrated row has %+v", moved)
	}

	if err := st.Delete("s1"); err != nil {
		t.Fatal(err)
	}
	if left, _ := st.SessionWorkItems("s1"); len(left) != 0 {
		t.Errorf("rows outlived the session: %+v", left)
	}
}

// workByID is a session's items keyed by their id, failing the test on a read error.
func workByID(t *testing.T, st *Store, sessionID string) map[string]SessionWork {
	t.Helper()
	items, err := st.SessionWorkItems(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]SessionWork, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	return byID
}

// A page a session publishes is filed under it and under each session tracking it, up to one
// nobody tracks, and under nobody else: not a detached spawn's maker, not an unrelated session. A
// republish updates the one row each holder has, and the holders keep the page after the
// publisher is archived and deleted.
func TestSessionWorkIsFiledUnderTheSessionsTrackingThePublisher(t *testing.T) {
	st := newTestStore(t)
	child := sample("child", "")
	child.ParentID = "root"
	// The board draws one level, so a grandchild is filed under the root and tracked by the
	// child that spawned it.
	grandchild := sample("grandchild", "")
	grandchild.ParentID, grandchild.SpawnedBy = "root", "child"
	detached := sample("detached", "work")
	detached.SpawnedBy = "child"
	for _, sess := range []Session{sample("root", "work"), child, grandchild, detached, sample("stranger", "work")} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Unix(1700000000, 0)
	if err := st.AttachSessionWork("grandchild", []SessionWork{
		{Source: "pages", Kind: "artifact", ID: "p1", URL: "https://pages.example.test/p1", Title: "Draft"},
	}, now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Hour)
	if err := st.AttachSessionWork("grandchild", []SessionWork{
		{Source: "pages", Kind: "artifact", ID: "p1", URL: "https://pages.example.test/p1?v=2", Title: "Final"},
	}, later); err != nil {
		t.Fatal(err)
	}
	for _, holder := range []string{"grandchild", "child", "root"} {
		items := workByID(t, st, holder)
		page, ok := items["p1"]
		if len(items) != 1 || !ok {
			t.Fatalf("%s holds %+v, want the one page", holder, items)
		}
		if page.URL != "https://pages.example.test/p1?v=2" || page.Title != "Final" {
			t.Errorf("%s: a republish did not replace the page: %+v", holder, page)
		}
		if !page.FirstSeen.Equal(now) || !page.UpdatedAt.Equal(later) {
			t.Errorf("%s: first seen %v, updated %v; want %v, %v", holder, page.FirstSeen, page.UpdatedAt, now, later)
		}
		if page.AttachedBy != "grandchild" || page.Publisher != "n-grandchild" {
			t.Errorf("%s: published by %q (%q), want the grandchild", holder, page.AttachedBy, page.Publisher)
		}
	}
	for _, other := range []string{"detached", "stranger"} {
		if items := workByID(t, st, other); len(items) != 0 {
			t.Errorf("%s, which does not track the publisher, holds %+v", other, items)
		}
	}

	// A detached spawn is nobody's to follow, so its maker does not get its pages.
	if err := st.AttachSessionWork("detached", []SessionWork{
		{Source: "pages", Kind: "artifact", ID: "p2", URL: "https://pages.example.test/p2"},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := workByID(t, st, "detached")["p2"]; !ok {
		t.Error("the detached spawn lost its own page")
	}
	if _, ok := workByID(t, st, "child")["p2"]; ok {
		t.Error("a detached spawn's page went on the session that made it")
	}

	if err := st.SetArchived("grandchild", true); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete("grandchild"); err != nil {
		t.Fatal(err)
	}
	for _, holder := range []string{"child", "root"} {
		page, ok := workByID(t, st, holder)["p1"]
		if !ok {
			t.Fatalf("%s lost the page with its publisher", holder)
		}
		if page.AttachedBy != "grandchild" || page.Publisher != "" {
			t.Errorf("%s: published by %q (%q), want the deleted grandchild's id and no name", holder, page.AttachedBy, page.Publisher)
		}
	}
}

// A tracker that is migrated or handed off keeps the pages the sessions it tracked published, and
// the session carrying on gets what they publish afterwards. A page the tracker published itself
// reads as its successor's own, and so does one attached late to the retired row.
func TestSessionWorkFollowsAMigratedOrHandedOffTracker(t *testing.T) {
	st := newTestStore(t)
	child := sample("child", "")
	child.ParentID = "root"
	for _, sess := range []Session{sample("root", "work"), child} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1700000000, 0)
	attach := func(sessionID, id string) {
		t.Helper()
		if err := st.AttachSessionWork(sessionID, []SessionWork{
			{Source: "pages", Kind: "artifact", ID: id, URL: "https://pages.example.test/" + id},
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	want := func(holder string, publishers map[string]string) {
		t.Helper()
		items := workByID(t, st, holder)
		if len(items) != len(publishers) {
			t.Fatalf("%s holds %+v, want %v", holder, items, publishers)
		}
		for id, by := range publishers {
			if got := items[id].AttachedBy; got != by {
				t.Errorf("%s: %s published by %q, want %q", holder, id, got, by)
			}
		}
	}
	attach("child", "c1")
	attach("root", "r1")

	moved := sample("moved", "work")
	moved.MigrationID = "root"
	if err := st.CreateSession(moved); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteMigration("root", "moved"); err != nil {
		t.Fatal(err)
	}
	want("moved", map[string]string{"c1": "child", "r1": "moved"})
	attach("child", "c2")
	want("moved", map[string]string{"c1": "child", "r1": "moved", "c2": "child"})

	// A handoff leaves the child under the retired row, whose successor carries on with it.
	if _, err := st.ReplaceSession(Session{ID: "fresh", Name: "fresh", Tool: "claude", Cwd: "/tmp", Status: "starting"}, "moved", "", nil); err != nil {
		t.Fatal(err)
	}
	want("fresh", map[string]string{"c1": "child", "r1": "fresh", "c2": "child"})
	attach("child", "c3")
	attach("moved", "m1")
	want("fresh", map[string]string{"c1": "child", "r1": "fresh", "c2": "child", "c3": "child", "m1": "fresh"})
	want("child", map[string]string{"c1": "child", "c2": "child", "c3": "child"})
}
