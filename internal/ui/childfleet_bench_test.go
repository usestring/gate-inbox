package ui

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// childFleetSessions is the fleet fixture with fan-outs under it: every
// fourth root session has kids children, in a spread of states, and one in
// five of those children has a terminal of its own. The plain fleet fixture
// has no children at all, so it never reaches the child fold, the child
// badge or the descendant walk the rail runs per row on a board where agents
// spawn agents -- which is the board this machine runs.
func childFleetSessions(roots, kids int) []store.Session {
	sessions := fleetSessions(roots)
	childStatuses := []string{
		status.Working, status.Finished, status.Dead, status.Waiting,
		status.Idle, status.Finished, status.Dead, status.Errored,
	}
	for i := 0; i < roots; i++ {
		if i%4 != 0 {
			continue
		}
		parent := sessions[i]
		for k := 0; k < kids; k++ {
			child := parent
			child.ID = fmt.Sprintf("%s-child-%d", parent.ID, k)
			child.Name = fmt.Sprintf("child-%d-of-%d", k, i)
			child.ParentID = parent.ID
			child.SpawnedBy = parent.ID
			child.Tool = "claude"
			child.Status = childStatuses[(i+k)%len(childStatuses)]
			child.LaunchPrompt = "run the suite and report what broke"
			// Some children are on work of their own, which their parent's
			// row carries as subtree work: the descendant walk's answer.
			if k%4 == 1 {
				if j := (i + 3*k) % roots; fleetHasWork(j) {
					child.LaunchPrompt = fmt.Sprintf("open PR #%d for %s and post the summary", fleetPR(j), fleetTicket(j))
				}
			}
			sessions = append(sessions, child)
			if k%5 == 0 {
				shell := child
				shell.ID = child.ID + "-sh"
				shell.Name = "sh-" + strconv.Itoa(k)
				shell.ParentID = child.ID
				shell.Tool = "zsh"
				shell.Status = status.Idle
				sessions = append(sessions, shell)
			}
		}
	}
	return sessions
}

// childFleetModel is fleetModel over childFleetSessions, with a few
// fan-outs opened and the rest folded behind their badges, and some archived
// children counted so the "(+N done)" half of the badge is drawn.
func childFleetModel(tb testing.TB, roots, kids, width, height int) *Model {
	tb.Helper()
	m := fleetModel(tb, roots, width, height)
	m.sessions = childFleetSessions(roots, kids)
	if cmd := m.refreshWork(); cmd != nil {
		cmd()
	}
	m.archivedChildren = map[string]int{}
	for i := 0; i < roots; i++ {
		if i%4 != 0 {
			continue
		}
		id := "sess-" + strconv.Itoa(i)
		if i%8 == 0 {
			m.setChildrenFolded(id, false)
		}
		if i%3 == 0 {
			m.archivedChildren[id] = i%5 + 1
		}
	}
	m.rebuildRows()
	m.placeCursor(len(m.rows) / 2)
	if sess, ok := m.selected(); ok {
		m.procFor = sess.ID
	}
	return m
}

// childFleetRoots and childFleetKids put the fixture near the live board the
// research measured: 452 unarchived rows, most of them children.
const (
	childFleetRoots = 87
	childFleetKids  = 15
)

func BenchmarkChildFleetFrame(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(size.name, func(b *testing.B) {
			m := childFleetModel(b, childFleetRoots, childFleetKids, size.width, size.height)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = m.frame()
			}
		})
	}
}

func BenchmarkChildFleetRebuildRows(b *testing.B) {
	m := childFleetModel(b, childFleetRoots, childFleetKids, 200, 50)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.rebuildRows()
	}
}

func BenchmarkChildFleetTriageFrame(b *testing.B) {
	m := childFleetModel(b, childFleetRoots, childFleetKids, 200, 50)
	m.triage = true
	m.rebuildRows()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.frame()
	}
}
