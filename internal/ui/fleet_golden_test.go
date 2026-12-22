package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
)

// goldenFrames is the file this package's render output is pinned to. It was
// written by the code as it stood before the render path was memoised, so a
// diff against it is the whole claim that memoising changed nothing: every
// cache in rendercache.go stores lipgloss's own answer, and this is what
// proves the stored answer is the one that would have been computed.
const goldenFrames = "testdata/fleet_frames.txt"

// goldenFramesDarwin holds the frames a Mac draws differently, because
// keymap.Display draws alt as ⌥ there. Each overrides the frame of the same
// case in goldenFrames, and a case it leaves out is drawn the same on both.
const goldenFramesDarwin = "testdata/fleet_frames_darwin.txt"

// goldenCases covers every surface the memoised renders reach: the rail's
// session, group and artifact rows, both densities, the triage queue, the
// group detail card, the header strip and the footer legend, at a rail-narrow
// width and a wide one, and at the tall sizes where a panel has more rows
// than the fleet has entries.
type goldenCase struct {
	name  string
	build func(t testing.TB) *Model
}

func goldenCases() []goldenCase {
	sized := func(n, w, h int) func(testing.TB) *Model {
		return func(t testing.TB) *Model { return fleetModel(t, n, w, h) }
	}
	return []goldenCase{
		{"n=6/120x34", sized(6, 120, 34)},
		{"n=6/120x24/focus", func(t testing.TB) *Model {
			m := fleetModel(t, 6, 120, 24)
			m.mode = modeFocus
			return m
		}},
		{"n=87/40x50", sized(87, 40, 50)},
		{"n=87/120x34", sized(87, 120, 34)},
		{"n=87/200x50", sized(87, 200, 50)},
		{"n=87/200x50/comfortable", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			m.comfortableRows = true
			return m
		}},
		{"n=87/200x50/triage", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			m.triage = true
			m.rebuildRows()
			return m
		}},
		{"n=87/200x50/cursor-on-root", func(t testing.TB) *Model {
			return fleetModel(t, 87, 200, 50).placeCursor(0)
		}},
		{"n=87/200x50/cursor-on-group", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			for i, row := range m.rows {
				if row.isGroup && !row.isRoot() {
					return m.placeCursor(i)
				}
			}
			return m
		}},
		{"n=87/200x50/cursor-on-artifact", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			for i, row := range m.rows {
				if row.isArtifact() {
					return m.placeCursor(i)
				}
			}
			return m
		}},
		{"n=87/200x50/searching", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			m.searching, m.search = true, "large"
			m.rebuildRows()
			return m
		}},
		{"n=87/200x50/scrolled-to-end", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			return m.placeCursor(len(m.rows) - 1)
		}},
		// A fleet the rail seats with rows to spare, which is where the
		// machine dock and the preview panel both used to leave a hole.
		{"n=30/200x100", sized(30, 200, 100)},
		// Taller still, and narrow with it: a fleet that overflows the rail
		// even here, so the dock lands at the foot the way it always did.
		{"n=87/120x120", sized(87, 120, 120)},
		// A phone: one panel wide, and short. 45x27 is the client with its
		// keyboard up, where the full dock still fits beside a list of twelve;
		// 45x20 folds the dock to a line and the legend to a row; 45x12 hides
		// the legend and moves the key-map hint into the header.
		{"n=87/45x27", sized(87, 45, 27)},
		{"n=87/45x20", sized(87, 45, 20)},
		{"n=87/45x12", sized(87, 45, 12)},
		{"n=87/45x12/comfortable", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 45, 12)
			m.comfortableRows = true
			return m
		}},
		// A session with messages waiting wears the inbox badge, and until
		// this case the corpus had none: the badge's glyph reached the
		// operator's iPad without ever having gone through the frame's
		// font-coverage guard, and broke there.
		{"n=87/200x50/inbox-badges", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 200, 50)
			m.queuedMessages = map[string]int{}
			for i, sess := range m.sessions {
				if i%3 == 0 {
					m.queuedMessages[sess.ID] = i%4 + 1
				}
			}
			m.rebuildRows()
			return m
		}},
		{"n=87/45x12/focus", func(t testing.TB) *Model {
			m := fleetModel(t, 87, 45, 12)
			m.mode = modeFocus
			return m
		}},
		// A linked worker's sessions sit among the ungrouped ones, named in
		// yellow with the host in the meta, one of them under the cursor.
		{"n=6/120x34/hosted", func(t testing.TB) *Model {
			m := withGoldenHost(fleetModel(t, 6, 120, 34), true)
			for i, row := range m.rows {
				if row.isHosted() {
					return m.placeCursor(i)
				}
			}
			return m
		}},
		// A worker that never answered has no sessions to list, so one
		// status row stands where they would land, here under the cursor.
		{"n=6/120x34/hosted-unreachable", func(t testing.TB) *Model {
			m := withGoldenHost(fleetModel(t, 6, 120, 34), false)
			for i, row := range m.rows {
				if row.hostHead {
					return m.placeCursor(i)
				}
			}
			return m
		}},
	}
}

// withGoldenHost links a "devbox" worker to a golden model, with the
// session list it last returned or, unanswered, a failed first pass.
func withGoldenHost(m *Model, answered bool) *Model {
	m.cfg.Hosts = map[string]config.Host{"devbox": {SSH: "devbox", LaunchTokenFile: "devbox.token"}}
	state := hostedHostState{err: errors.New("no route to host")}
	if answered {
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		state = hostedHostState{at: at, snapshot: sessioncmd.HostSnapshot{Sessions: []sessioncmd.HostSession{
			{ID: "a1b2c3d4", Name: "index-build", Status: status.Working, Running: true, CreatedAt: at},
			{ID: "ffee0011", Name: "atlas-retro", Status: status.Waiting, Running: true, CreatedAt: at},
		}}}
	}
	m.hosted = hostedRail{hosts: map[string]hostedHostState{"devbox": state}}
	m.rebuildRows()
	return m
}

func goldenBody(t testing.TB) string {
	var b strings.Builder
	for _, c := range goldenCases() {
		fmt.Fprintf(&b, "=== %s\n%s\n", c.name, c.build(t).frame())
	}
	return b.String()
}

// goldenBodyFor is goldenBody with keys drawn as they are on goos, so that
// both goldens are rendered and checked whatever the host is.
func goldenBodyFor(t testing.TB, goos string) string {
	restore := keymap.UseOSForTests(goos)
	defer restore()
	return goldenBody(t)
}

// TestFleetFramesAreUnchanged is the guard on the render-path optimisation.
// Set GATE_INBOX_GOLDEN=write to re-record, which is only ever correct when the
// rendered output is meant to change. Either host re-records both files.
func TestFleetFramesAreUnchanged(t *testing.T) {
	linux := goldenBodyFor(t, "linux")
	darwin := goldenBodyFor(t, "darwin")
	if envname.Get(envname.Golden) == "write" {
		shared := goldenSections(linux)
		var changed strings.Builder
		for _, frame := range strings.Split(darwin, "=== ")[1:] {
			name, body, _ := strings.Cut(frame, "\n")
			if body != shared[name] {
				changed.WriteString("=== " + frame)
			}
		}
		for path, body := range map[string]string{goldenFrames: linux, goldenFramesDarwin: changed.String()} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Skip("recorded " + goldenFrames + " and " + goldenFramesDarwin)
	}
	baseline, err := os.ReadFile(goldenFrames)
	if err != nil {
		t.Fatal(err)
	}
	overrides, err := os.ReadFile(goldenFramesDarwin)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]map[string]string{
		"linux":  goldenSections(string(baseline)),
		"darwin": goldenSections(string(baseline)),
	}
	for name, frame := range goldenSections(string(overrides)) {
		expected["darwin"][name] = frame
	}
	for goos, got := range map[string]string{"linux": linux, "darwin": darwin} {
		for name, frame := range goldenSections(got) {
			t.Run(goos+"/"+name, func(t *testing.T) {
				if frame != expected[goos][name] {
					t.Fatalf("frame differs\n got: %q\nwant: %q", frame, expected[goos][name])
				}
			})
		}
	}
}

// TestGoldenFramesFillTheirSize holds every recorded frame, on every OS, to the
// width and height in its case name. Only one OS can re-record each golden
// file, so a frame patched by hand on the other one fails here first instead
// of only in that OS's CI.
func TestGoldenFramesFillTheirSize(t *testing.T) {
	for _, path := range []string{goldenFrames, goldenFramesDarwin} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, frame := range goldenSections(string(body)) {
			var w, h int
			size := strings.Split(name, "/")[1]
			if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil {
				t.Fatalf("%s: case %q names no size: %v", path, name, err)
			}
			lines := strings.Split(strings.TrimSuffix(frame, "\n"), "\n")
			if len(lines) != h {
				t.Errorf("%s %s: %d lines, want %d", path, name, len(lines), h)
			}
			for i, line := range lines {
				if got := ansi.StringWidth(line); got != w {
					t.Errorf("%s %s: line %d is %d cells, want %d", path, name, i+1, got, w)
				}
			}
		}
	}
}

func goldenSections(body string) map[string]string {
	sections := make(map[string]string)
	for _, frame := range strings.Split(body, "=== ")[1:] {
		name, content, _ := strings.Cut(frame, "\n")
		sections[name] = content
	}
	return sections
}
