package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A tracked session wears "tracked: <name>" on its row, an inherited
// workload included, and an untracked one wears nothing.
func TestATrackedSessionSaysSoOnItsRow(t *testing.T) {
	m := buildModel(t)
	for _, sess := range []store.Session{
		{ID: "p1", Name: "parent", Tool: "claude", Cwd: "/tmp", Status: status.Idle, TrackUsageAs: "raf-every-6h"},
		{ID: "c1", Name: "child", Tool: "claude", Cwd: "/tmp", Status: status.Idle, ParentID: "p1", TrackUsageAs: "raf-every-6h"},
		{ID: "u1", Name: "plain", Tool: "claude", Cwd: "/tmp", Status: status.Idle},
	} {
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatalf("create session %q: %v", sess.ID, err)
		}
	}
	loadStoredRows(t, m)
	m.setChildrenFolded("p1", false)
	m.rebuildRows()
	m.width, m.height = 160, 40
	rail := ansi.Strip(railLinesText(m.railLines(80, m.listBodyHeight())))
	if n := strings.Count(rail, "tracked: raf-every-6h"); n != 2 {
		t.Fatalf("rail shows the badge %d times, want on the parent and its child:\n%s", n, rail)
	}
	for _, line := range strings.Split(rail, "\n") {
		if strings.Contains(line, "plain") && strings.Contains(line, "tracked") {
			t.Fatalf("an untracked row is badged: %q", line)
		}
	}
}

// The badge gives way to the bare word, then to nothing, and never to a
// cut name.
func TestTheTrackedBadgeShrinksWithTheRoom(t *testing.T) {
	sess := store.Session{TrackUsageAs: "raf-every-6h"}
	for room, want := range map[int]string{40: badgeGap + "tracked: raf-every-6h", 10: badgeGap + "tracked", 5: ""} {
		if got := ansi.Strip(trackedBadge(sess, room)); got != want {
			t.Errorf("room %d: %q, want %q", room, got, want)
		}
	}
	if got := trackedBadge(store.Session{}, 40); got != "" {
		t.Errorf("an untracked session's badge = %q", got)
	}
}
