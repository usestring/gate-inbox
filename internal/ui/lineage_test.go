package ui

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// The functions below are the scans lineage.go replaced, as they stood. The
// index must give every caller the answer they gave.

func refDescendants(m *Model, sessID string) []store.Session {
	var out []store.Session
	visited := map[string]bool{sessID: true}
	frontier := []string{sessID}
	for len(frontier) > 0 {
		var next []string
		for _, sess := range m.sessions {
			if visited[sess.ID] || !slices.Contains(frontier, sess.ParentID) {
				continue
			}
			visited[sess.ID] = true
			next = append(next, sess.ID)
			if !sess.Archived {
				out = append(out, sess)
			}
		}
		frontier = next
	}
	return out
}

func refChildCounts(m *Model, parentID string) map[string]int {
	counts := map[string]int{}
	for _, sess := range m.sessions {
		if sess.ParentID == parentID && !sess.Archived && m.foldsAway(sess) {
			counts[m.shownStatus(sess)]++
		}
	}
	return counts
}

func refHasChildren(m *Model, sessID string) bool {
	if sessID == "" {
		return false
	}
	for _, sess := range m.sessions {
		if sess.ParentID == sessID && m.foldsAway(sess) {
			return true
		}
	}
	return false
}

func refCursorAncestors(m *Model) map[string]bool {
	ancestors := map[string]bool{}
	if m.railCursorSess == "" {
		return ancestors
	}
	parents := make(map[string]string, len(m.sessions))
	for _, sess := range m.sessions {
		parents[sess.ID] = sess.ParentID
	}
	for id := parents[m.railCursorSess]; id != "" && !ancestors[id]; id = parents[id] {
		ancestors[id] = true
	}
	return ancestors
}

// lineageFixtures are boards with the shapes the index has to get right:
// fan-outs with shells under children, archived parents with live children,
// archived children, a parent_id cycle, a row listed twice, and an extension
// helper whose role keeps it on screen.
func lineageFixtures(t *testing.T) map[string]*Model {
	cycle := lineageFleet(t, 120, 34)
	for i := range cycle.sessions {
		switch cycle.sessions[i].ID {
		case "sess-1":
			cycle.sessions[i].ParentID = "sess-2"
		case "sess-2":
			cycle.sessions[i].ParentID = "sess-1"
		case "sess-4-child-1":
			cycle.sessions[i].ParentID = "sess-4-child-1-sh"
		}
	}
	cycle.sessions = append(cycle.sessions, cycle.sessions[5], cycle.sessions[40])

	archivedParents := childFleetModel(t, 24, 6, 120, 34)
	for i := range archivedParents.sessions {
		if id := archivedParents.sessions[i].ID; id == "sess-0" || id == "sess-8-child-0" {
			archivedParents.sessions[i].Archived = true
		}
	}

	roles := childFleetModel(t, 12, 4, 120, 34)
	roles.hibernated = []string{"sess-0-child-1", "sess-4-child-2"}
	for i := range roles.sessions {
		if strings.HasSuffix(roles.sessions[i].ID, "-child-3") {
			roles.sessions[i].Role = "supervisor/reviewer"
		}
	}

	return map[string]*Model{
		"fan-outs":         childFleetModel(t, 87, 15, 200, 50),
		"golden":           lineageFleet(t, 200, 50),
		"cycle":            cycle,
		"archived-parents": archivedParents,
		"roles":            roles,
		"no-children":      fleetModel(t, 87, 200, 50),
	}
}

func TestLineageMatchesTheScansItReplaced(t *testing.T) {
	for name, m := range lineageFixtures(t) {
		t.Run(name, func(t *testing.T) {
			ids := []string{"", "missing"}
			for _, sess := range m.sessions {
				ids = append(ids, sess.ID)
			}
			check := func(t *testing.T) {
				for _, id := range ids {
					if got, want := m.descendants(id), refDescendants(m, id); !reflect.DeepEqual(got, want) {
						t.Errorf("descendants(%q): got %d sessions, want %d", id, len(got), len(want))
					}
					if got, want := m.childCounts(id), refChildCounts(m, id); !maps.Equal(got, want) {
						t.Errorf("childCounts(%q) = %v, want %v", id, got, want)
					}
					if got, want := m.hasChildren(id), refHasChildren(m, id); got != want {
						t.Errorf("hasChildren(%q) = %v, want %v", id, got, want)
					}
				}
				for _, cursor := range []string{"", "missing", "sess-4-child-3", "sess-4-child-1-sh", "sess-1", "sess-8"} {
					m.railCursorSess = cursor
					if got, want := m.cursorAncestors(), refCursorAncestors(m); !maps.Equal(got, want) {
						t.Errorf("cursorAncestors() at %q = %v, want %v", cursor, got, want)
					}
				}
			}
			// Unheld, every question builds its own answer.
			t.Run("unheld", check)
			// Held, as a tree build and a frame hold it: one index answers
			// every question, the cursor moving between them included.
			t.Run("held", func(t *testing.T) {
				release := m.holdLineage()
				defer release()
				check(t)
			})
			if m.lineageMemo != nil {
				t.Fatal("a released hold left its index behind")
			}
		})
	}
}

// TestLineageHoldNests is the guarantee holdLineage makes to a build that
// runs inside a frame: the inner hold has its own index and gives the outer
// one back, and releasing twice is harmless.
func TestLineageHoldNests(t *testing.T) {
	m := childFleetModel(t, 12, 4, 120, 34)
	releaseOuter := m.holdLineage()
	outer := m.lineageMemo
	releaseInner := m.holdLineage()
	if m.lineageMemo == outer || m.lineageMemo == nil {
		t.Fatal("a nested hold reused the outer index")
	}
	releaseInner()
	releaseInner()
	if m.lineageMemo != outer {
		t.Fatal("releasing the inner hold did not give the outer index back")
	}
	releaseOuter()
	if m.lineageMemo != nil {
		t.Fatal("releasing the outer hold left an index behind")
	}
}

// TestLineageSeesAHandlersChange is why only a build and a frame hold an
// index: between them a handler changes the fleet and asks again, and must
// read what it just changed.
func TestLineageSeesAHandlersChange(t *testing.T) {
	m := childFleetModel(t, 12, 4, 120, 34)
	before := m.childCounts("sess-0")
	for i := range m.sessions {
		if m.sessions[i].ParentID == "sess-0" {
			m.sessions[i].Archived = true
		}
	}
	if got := m.childCounts("sess-0"); len(got) != 0 {
		t.Fatalf("after archiving every child, childCounts = %v (was %v)", got, before)
	}
	if got := m.descendants("sess-0"); len(got) != len(refDescendants(m, "sess-0")) {
		t.Fatalf("descendants after the change = %d sessions, want %d", len(got), len(refDescendants(m, "sess-0")))
	}
}
