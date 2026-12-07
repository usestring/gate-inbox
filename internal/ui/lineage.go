package ui

import (
	"slices"

	"github.com/usestring/gate-inbox/internal/store"
)

// lineage is the parent and child structure of m.sessions, worked out once
// for a tree build or a frame instead of once per row.
//
// The tree asks whether a session's children are shown for every session it
// places. A frame asks for each row's child badge, fold glyph and subtree
// work. Each of those questions used to be a walk over every session, and
// cursorAncestors built a map of every session on each one. At 450 rows that
// was most of a tree build and 40% of a frame.
//
// Nothing changes m.sessions while a tree is built or a frame is painted,
// because both run inside one Bubble Tea message on the event loop. So a
// build or a paint holds one lineage for its length (holdLineage) and drops
// it on the way out. Anywhere else, m.lineage hands back a fresh one per
// question, so a key handler that changes the fleet and then asks reads what
// it just changed.
type lineage struct {
	// kids holds each parent's children as indexes into m.sessions, in
	// m.sessions order. Archived children are included: callers filter.
	kids map[string][]int
	// counts is childCounts per parent, filled the first time it is asked.
	counts map[string]map[string]int
	// ancestors is cursorAncestors for ancestorsOf, the session the tree is
	// built around when it was asked.
	ancestors   map[string]bool
	ancestorsOf string
}

// lineage returns the lineage held for the current build or frame, or a
// fresh one when nothing holds one.
func (m *Model) lineage() *lineage {
	if m.lineageMemo != nil {
		return m.lineageMemo
	}
	return &lineage{}
}

// holdLineage keeps one lineage until the returned release is called. A
// nested hold keeps its own and puts the outer one back on release, and a
// second release does nothing.
func (m *Model) holdLineage() (release func()) {
	prev := m.lineageMemo
	m.lineageMemo = &lineage{}
	released := false
	return func() {
		if !released {
			released = true
			m.lineageMemo = prev
		}
	}
}

// childIndexes is parentID's children, archived ones included, as indexes
// into m.sessions in its order. The index holds real parents only, so a board
// with no fan-outs builds an empty one; the roots, which every caller asks
// about by a session's own ID and so never as "", are scanned for.
func (m *Model) childIndexes(parentID string) []int {
	if parentID == "" {
		var roots []int
		for i := range m.sessions {
			if m.sessions[i].ParentID == "" {
				roots = append(roots, i)
			}
		}
		return roots
	}
	l := m.lineage()
	if l.kids == nil {
		l.kids = map[string][]int{}
		for i := range m.sessions {
			if parent := m.sessions[i].ParentID; parent != "" {
				l.kids[parent] = append(l.kids[parent], i)
			}
		}
	}
	return l.kids[parentID]
}

// descendants is every session under sessID, nearest first. Archived ones are
// left out, since work the operator put away should not come back on the
// parent, but their own live children are not.
//
// Each level is in m.sessions order: the walk takes the next level's
// candidates from every session in the frontier and sorts their indexes, so
// a parent listed later does not put its children ahead of an earlier
// parent's.
func (m *Model) descendants(sessID string) []store.Session {
	var out []store.Session
	visited := map[string]bool{sessID: true}
	frontier := []string{sessID}
	var level []int
	for len(frontier) > 0 {
		level = level[:0]
		for _, id := range frontier {
			level = append(level, m.childIndexes(id)...)
		}
		slices.Sort(level)
		level = slices.Compact(level)
		var next []string
		for _, i := range level {
			sess := m.sessions[i]
			if visited[sess.ID] {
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
