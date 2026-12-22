package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/envname"
)

// lineageFrames pins the rail over a board of fan-outs: folded and open
// children, child badges with archived tallies, subtree work on a parent,
// shells under children, the cursor inside a folded branch, triage, search
// and focus. It was recorded by the code before the child fold, the badge
// and the descendant walk read from one index per build and per frame, so a
// diff against it is the claim that the index changed no answer.
//
// The fleet_frames prefix keeps it out of the captured panes that
// TestEveryCapturedPaneHoldsASendAsRecorded reads every testdata file as.
const lineageFrames = "testdata/fleet_frames_lineage.txt"

func lineageCases() []goldenCase {
	sized := func(w, h int) func(testing.TB) *Model {
		return func(t testing.TB) *Model { return lineageFleet(t, w, h) }
	}
	onChild := func(w, h int, folded bool) func(testing.TB) *Model {
		return func(t testing.TB) *Model {
			m := lineageFleet(t, w, h)
			// sess-4 is folded; putting the cursor on its child has to open
			// it, which is the cursorAncestors answer.
			if folded {
				m.railCursorSess = "sess-4-child-3"
			} else {
				m.railCursorSess = "sess-8-child-3"
			}
			m.rebuildRows()
			for i, row := range m.rows {
				if row.isSession() && row.sess.ID == m.railCursorSess {
					return m.placeCursor(i)
				}
			}
			return m
		}
	}
	return []goldenCase{
		{"lineage/40x50", sized(40, 50)},
		{"lineage/120x34", sized(120, 34)},
		{"lineage/200x50", sized(200, 50)},
		{"lineage/45x12", sized(45, 12)},
		{"lineage/200x50/cursor-in-folded", onChild(200, 50, true)},
		{"lineage/200x50/cursor-in-open", onChild(200, 50, false)},
		{"lineage/200x50/comfortable", func(t testing.TB) *Model {
			m := lineageFleet(t, 200, 50)
			m.comfortableRows = true
			return m
		}},
		{"lineage/200x50/triage", func(t testing.TB) *Model {
			m := lineageFleet(t, 200, 50)
			m.triage = true
			m.rebuildRows()
			return m
		}},
		{"lineage/200x50/searching", func(t testing.TB) *Model {
			m := lineageFleet(t, 200, 50)
			m.searching, m.search = true, "child-3"
			m.rebuildRows()
			return m
		}},
		{"lineage/120x24/focus", func(t testing.TB) *Model {
			m := lineageFleet(t, 120, 24)
			m.mode = modeFocus
			return m
		}},
		{"lineage/200x50/focus", func(t testing.TB) *Model {
			m := lineageFleet(t, 200, 50)
			m.mode = modeFocus
			return m
		}},
		{"lineage/120x34/cycle", func(t testing.TB) *Model {
			m := lineageFleet(t, 120, 34)
			// A hand-edited parent_id cycle and a row listed twice: the
			// tree, the badge and the descendant walk must each still end.
			for i := range m.sessions {
				switch m.sessions[i].ID {
				case "sess-1":
					m.sessions[i].ParentID = "sess-2"
				case "sess-2":
					m.sessions[i].ParentID = "sess-1"
				}
			}
			m.sessions = append(m.sessions, m.sessions[5])
			m.rebuildRows()
			return m
		}},
	}
}

// lineageFleet is the fan-out fixture at the golden's size, with a few
// children archived so the live counts and the descendant walk both have
// rows to leave out.
func lineageFleet(t testing.TB, w, h int) *Model {
	m := childFleetModel(t, 24, 6, w, h)
	for i := range m.sessions {
		if strings.HasSuffix(m.sessions[i].ID, "-child-2") && strings.HasPrefix(m.sessions[i].ID, "sess-1") {
			m.sessions[i].Archived = true
		}
	}
	m.rebuildRows()
	return m
}

// rowsDump is the tree as data, beside the frame as pixels: a fold that
// moved a row off screen would show here even where the frame crops it.
func rowsDump(m *Model) string {
	var b strings.Builder
	for i, row := range m.rows {
		cursorMark := " "
		if i == m.cursor {
			cursorMark = ">"
		}
		fmt.Fprintf(&b, "%s%d %s\n", cursorMark, row.depth, rowKey(row))
	}
	return b.String()
}

func lineageBody(t testing.TB) string {
	var b strings.Builder
	for _, c := range lineageCases() {
		m := c.build(t)
		fmt.Fprintf(&b, "=== %s\n%s\n--- rows\n%s", c.name, m.frame(), rowsDump(m))
	}
	return b.String()
}

func TestLineageFramesAreUnchanged(t *testing.T) {
	// The golden is recorded on Linux, where CI compares it. A Mac spells alt
	// as ⌥ in the frames' key hints (keymap.Display), so there it would
	// neither match nor be safe to re-record over the Linux frames.
	if runtime.GOOS == "darwin" {
		t.Skip("recorded on Linux: macOS spells alt as ⌥ in the key hints")
	}
	got := lineageBody(t)
	if envname.Get(envname.Golden) == "write" {
		if err := os.MkdirAll(filepath.Dir(lineageFrames), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lineageFrames, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Skip("recorded " + lineageFrames)
	}
	want, err := os.ReadFile(lineageFrames)
	if err != nil {
		t.Fatal(err)
	}
	wantSections, gotSections := goldenSections(string(want)), goldenSections(got)
	if len(gotSections) != len(wantSections) {
		t.Fatalf("%d cases, golden has %d", len(gotSections), len(wantSections))
	}
	for name, frame := range gotSections {
		t.Run(name, func(t *testing.T) {
			if frame != wantSections[name] {
				t.Fatalf("frame differs\n got: %q\nwant: %q", frame, wantSections[name])
			}
		})
	}
}
