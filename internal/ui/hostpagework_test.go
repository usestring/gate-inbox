package ui

import (
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
	"github.com/usestring/gate-inbox/internal/workspec"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

// A page a child published to a configured host from its shell goes on the child's row and its
// parent's, as a Claude artifact does. Publishing a new version moves both rows to the new
// address instead of adding a second page.
func TestAChildsConfiguredHostPageRollsUpAndRepublishesInPlace(t *testing.T) {
	host, err := workspec.NewPageHost("pages", `pagectl publish`,
		`https://pages\.example\.com/review\?artifact=(?P<id>[A-Za-z0-9_]+)[^\s"]*`, `"name":\s*"([^"]+)"`, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	parent := store.Session{ID: "p", Name: "manager", Tool: "claude", Cwd: "/repo", Status: status.Idle}
	child := store.Session{ID: "c", Name: "page-writer", Tool: "claude", Cwd: "/repo", Status: status.Idle, ParentID: "p"}
	for _, sess := range []store.Session{parent, child} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	const (
		v1 = "https://pages.example.com/review?artifact=art_1&version=ver_1"
		v2 = "https://pages.example.com/review?artifact=art_1&version=ver_2"
	)
	path := filepath.Join(t.TempDir(), "c.jsonl")
	writeJSONLines(t, path,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"cat","name":"Bash","input":{"command":"cat old.json"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"cat","content":"{\"artifact\":{\"name\":\"Old\"},\"links\":{\"review\":\"https://pages.example.com/review?artifact=art_old&version=ver_1\"}}"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"Bash","input":{"command":"pagectl publish ./fleet.html"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"{\"artifact\":{\"name\":\"Fleet audit\"},\"links\":{\"review\":\"`+v1+`\"}}"}]}}`,
	)
	history := search.New(search.Options{PageHosts: []workspec.PageHost{host}})
	defer history.Close()
	refresh := func() {
		t.Helper()
		for i := 0; i < 10; i++ {
			if p, err := history.Refresh([]search.Target{{Key: "c", Tool: search.ToolClaude, Path: path}}, 1<<20); err != nil {
				t.Fatal(err)
			} else if p.Done {
				break
			}
		}
	}
	refresh()
	m := &Model{
		width: 100, height: 30, history: history, store: st, collapsed: map[string]bool{},
		work:     worktracker.New(fakeGit{}, fakePRs{health: forge.Health{OK: true}}, fakeTickets{health: forge.Health{OK: true}}),
		sessions: []store.Session{parent, child},
	}
	want := func(when, sessID, url, title, from string) {
		t.Helper()
		var got []workRow
		for _, row := range m.workRowsFor(sessID) {
			if row.kind == kindArtifact {
				got = append(got, row)
			}
		}
		if len(got) != 1 || got[0].url != url || got[0].label != title || got[0].from != from {
			t.Fatalf("%s: %s's pages = %+v, want the one page %s %q from %q", when, sessID, got, url, title, from)
		}
	}

	// The parent is read before the child in a pass, so the page the child's pass files under
	// it shows from the next one.
	m.runWork(t)
	m.runWork(t)
	want("published", "c", v1, "Fleet audit", "")
	want("published", "p", v1, "Fleet audit", "page-writer")

	writeJSONLines(t, path,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"p2","name":"Bash","input":{"command":"pagectl publish ./fleet.html --artifact art_1"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p2","content":"{\"artifact\":{\"name\":\"Fleet audit v2\"},\"links\":{\"review\":\"`+v2+`\"}}"}]}}`,
	)
	refresh()
	m.runWork(t)
	m.runWork(t)
	want("republished", "c", v2, "Fleet audit v2", "")
	want("republished", "p", v2, "Fleet audit v2", "page-writer")

	// A restart onto a new index still has the page, from the store.
	m.history = search.New(search.Options{PageHosts: []workspec.PageHost{host}})
	defer m.history.Close()
	m.runWork(t)
	want("after the index forgot", "c", v2, "Fleet audit v2", "")
}

// The same, for a host whose page link is a per-version content address: the id comes from the
// review link in the same result, so republishing keeps one row that opens the newest link.
func TestAContentLinkPageKeepsOneRowByTheResultsID(t *testing.T) {
	host, err := workspec.NewPageHost("pages", `pagectl publish`,
		`https://[a-z0-9-]+\.content\.example\.com/`, `"name":\s*"([^"]+)"`, `/review\?artifact=([A-Za-z0-9_]+)`)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	parent := store.Session{ID: "p", Name: "manager", Tool: "claude", Cwd: "/repo", Status: status.Idle}
	child := store.Session{ID: "c", Name: "page-writer", Tool: "claude", Cwd: "/repo", Status: status.Idle, ParentID: "p"}
	for _, sess := range []store.Session{parent, child} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	const (
		v1 = "https://tok1.content.example.com/"
		v2 = "https://tok2.content.example.com/"
	)
	path := filepath.Join(t.TempDir(), "c.jsonl")
	writeJSONLines(t, path,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"cat","name":"Bash","input":{"command":"cat old.json"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"cat","content":"{\"artifact\":{\"name\":\"Old\"},\"links\":{\"review\":\"https://pages.example.com/review?artifact=art_old&version=ver_1\",\"version\":\"https://tok0.content.example.com/\"}}"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"Bash","input":{"command":"pagectl publish ./fleet.html"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"{\"artifact\":{\"name\":\"Fleet audit\"},\"links\":{\"review\":\"https://pages.example.com/review?artifact=art_1&version=ver_1\",\"version\":\"`+v1+`\"}}"}]}}`,
	)
	history := search.New(search.Options{PageHosts: []workspec.PageHost{host}})
	defer history.Close()
	refresh := func() {
		t.Helper()
		for i := 0; i < 10; i++ {
			if p, err := history.Refresh([]search.Target{{Key: "c", Tool: search.ToolClaude, Path: path}}, 1<<20); err != nil {
				t.Fatal(err)
			} else if p.Done {
				break
			}
		}
	}
	refresh()
	m := &Model{
		width: 100, height: 30, history: history, store: st, collapsed: map[string]bool{},
		work:     worktracker.New(fakeGit{}, fakePRs{health: forge.Health{OK: true}}, fakeTickets{health: forge.Health{OK: true}}),
		sessions: []store.Session{parent, child},
	}
	want := func(when, sessID, url, title, from string) {
		t.Helper()
		var got []workRow
		for _, row := range m.workRowsFor(sessID) {
			if row.kind == kindArtifact {
				got = append(got, row)
			}
		}
		if len(got) != 1 || got[0].url != url || got[0].label != title || got[0].from != from {
			t.Fatalf("%s: %s's pages = %+v, want the one page %s %q from %q", when, sessID, got, url, title, from)
		}
	}

	// The parent is read before the child in a pass, so the page the child's pass files under
	// it shows from the next one.
	m.runWork(t)
	m.runWork(t)
	want("published", "c", v1, "Fleet audit", "")
	want("published", "p", v1, "Fleet audit", "page-writer")

	writeJSONLines(t, path,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"p2","name":"Bash","input":{"command":"pagectl publish ./fleet.html --artifact art_1"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p2","content":"{\"artifact\":{\"name\":\"Fleet audit v2\"},\"links\":{\"review\":\"https://pages.example.com/review?artifact=art_1&version=ver_2\",\"version\":\"`+v2+`\"}}"}]}}`,
	)
	refresh()
	m.runWork(t)
	m.runWork(t)
	want("republished", "c", v2, "Fleet audit v2", "")
	want("republished", "p", v2, "Fleet audit v2", "page-writer")

	// A restart onto a new index still has the page, from the store.
	m.history = search.New(search.Options{PageHosts: []workspec.PageHost{host}})
	defer m.history.Close()
	m.runWork(t)
	want("after the index forgot", "c", v2, "Fleet audit v2", "")
}
