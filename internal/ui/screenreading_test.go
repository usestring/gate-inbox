package ui

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// recordedScreens is every captured pane the repository keeps, stripped the
// way the poller strips a capture, keyed by its path.
func recordedScreens(t testing.TB) map[string]string {
	t.Helper()
	screens := map[string]string{}
	for _, root := range []string{"testdata", "../status/testdata", "../dialog/testdata"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			// fleet_frames holds frames of a rendered board, not a pane.
			if ext := filepath.Ext(path); ext != ".ansi" && ext != ".txt" || strings.HasPrefix(d.Name(), "fleet_frames") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			screens[path] = ansi.Strip(string(raw))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(screens) < 20 {
		t.Fatalf("found %d recorded screens; the walk lost its fixtures", len(screens))
	}
	return screens
}

// readFromScratch is what the pass derived from a screen before it kept the
// reading: each value computed again, with the footer read by the pattern
// alone rather than behind its literal check.
func readFromScratch(p *poller, tool, clean string, width int) screenReading {
	r := screenReading{of: clean, tool: tool, width: width, ok: true, search: paneSearchText(clean, width)}
	if region, ok := p.engine.ActivityRegion(tool, clean); ok {
		r.activity, r.hasActivity = activityExcerpt(region), true
	}
	if tool == "claude" {
		if found := claudeModeLine.FindAllStringSubmatch(clean, -1); len(found) > 0 {
			r.mode, r.hasMode = found[len(found)-1][1], true
		}
	}
	return r
}

// widestRow is the width of a screen's widest row, the narrowest pane that
// could have shown it: at that width every row that reaches it reads as
// wrapped, which is the most joining a recorded screen can be put through.
func widestRow(clean string) int {
	widest := 0
	for _, row := range strings.Split(clean, "\n") {
		widest = max(widest, ansi.StringWidth(row))
	}
	return widest
}

func sameBacking(a, b string) bool {
	return len(a) == len(b) && unsafe.StringData(a) == unsafe.StringData(b)
}

// shippedPoller is a poller reading screens with the shipped config, and
// that config's tools.
func shippedPoller(t testing.TB) (*poller, []string) {
	t.Helper()
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := status.NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &poller{engine: engine}, slices.Sorted(maps.Keys(cfg.Tools))
}

// The reading kept with a sample is the reading the pass would have taken
// off the same screen afresh, for every recorded pane as every tool, and it
// is taken again whenever the screen, the tool or the width is not the one it
// names.
func TestScreenReadingIsAFreshReadOfTheSameScreen(t *testing.T) {
	p, cfgTools := shippedPoller(t)
	screens := recordedScreens(t)
	// Footers the fixtures do not cover, from TestPaneModeReadsClaudeFooters.
	screens["plan"] = "❯ \n  work | Opus 5.5 | 4%\n  ⏸ plan mode on (shift+tab to cycle)\n"
	screens["quoted above"] = "  ⏸ plan mode on\nsome output\n  ⏵⏵ auto mode on\n"
	screens["empty"] = ""
	modes := 0
	for _, path := range slices.Sorted(maps.Keys(screens)) {
		clean := screens[path]
		width := widestRow(clean)
		for _, tool := range cfgTools {
			want := readFromScratch(p, tool, clean, width)
			got := p.readScreen(screenReading{}, tool, clean, width)
			if got != want {
				t.Fatalf("%s as %s: reading %+v, want %+v", path, tool, got, want)
			}
			if got.hasMode {
				modes++
			}
			// The same screen, even as a different string, reuses it.
			if again := p.readScreen(got, tool, strings.Clone(clean), width); again != got || !sameBacking(again.search, got.search) {
				t.Fatalf("%s as %s: the same screen was read again", path, tool)
			}
			// A different tool, screen or width never does.
			for _, other := range cfgTools {
				if other != tool {
					if r := p.readScreen(got, other, clean, width); r != readFromScratch(p, other, clean, width) {
						t.Fatalf("%s as %s kept the reading it took as %s", path, other, tool)
					}
				}
			}
			changed := clean + "\nnew output"
			if r := p.readScreen(got, tool, changed, width); r != readFromScratch(p, tool, changed, width) {
				t.Fatalf("%s as %s kept its reading over a changed screen", path, tool)
			}
			if r := p.readScreen(got, tool, clean, width+1); r != readFromScratch(p, tool, clean, width+1) {
				t.Fatalf("%s as %s kept its reading over a resized pane", path, tool)
			}
		}
	}
	if modes == 0 {
		t.Fatal("no recorded screen showed a mode footer; the test proves nothing about it")
	}
}

// The literal check in front of the footer pattern never hides a footer the
// pattern would have read.
func FuzzPaneModeLiteralKeepsEveryFooter(f *testing.F) {
	for _, seed := range []string{
		"  ⏸ plan mode on (shift+tab to cycle)\n",
		"  ⏵⏵ auto mode on · 1 shell\n",
		"  ⏵ accept edits mode on\n",
		"  ⏸ plan mode once\n",
		"  ⏸ plan mode\ton\n",
		"  ⏸ plan  mode on\n",
		"⏸ mode on\n",
		"❯ \n",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, clean string) {
		got, ok := paneMode("claude", clean)
		want, wantOK := "", false
		if found := claudeModeLine.FindAllStringSubmatch(clean, -1); len(found) > 0 {
			want, wantOK = found[len(found)-1][1], true
		}
		if got != want || ok != wantOK {
			t.Fatalf("paneMode(%q) = %q, %v; the pattern alone reads %q, %v", clean, got, ok, want, wantOK)
		}
	})
}

// What a pass reports from a pane it did not recapture is what it reported
// when it did: the search text, the working excerpt and the plan-mode
// estimate. A recapture of the same screen keeps the reading, and a changed
// screen is read again.
func TestSkippedPaneReportsWhatItsLastCaptureShowed(t *testing.T) {
	m := buildModel(t)
	frame := "⏺ Reading The Poller\n  ⎿  internal/ui/poller.go\n✻ Working… (esc to interrupt)\n❯ \n  ⏸ plan mode on (shift+tab to cycle)\n"
	tool := m.cfg.Tools["claude"]
	tool.Command = "sh -c " + tmux.ShellQuote("printf %s "+tmux.ShellQuote(frame)+"; exec cat"+soleWriter)
	tool.ActivityCutoff = "(?m)^❯"
	m.cfg.Tools["claude"] = tool
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	sess := cadenceSession(t, m, "claude")
	settledPane(t, m, sess.ID, "plan mode on")
	m.poller.setInput(false, "")
	type seen struct {
		search, activity string
		turn             time.Duration
	}
	pass := func(force bool, captured int) seen {
		t.Helper()
		var stats passStat
		msg, ok := m.poller.refreshPass(&stats, force).(refreshMsg)
		if !ok {
			t.Fatal("pass failed")
		}
		if stats.captured != captured {
			t.Fatalf("pass captured %d panes, want %d", stats.captured, captured)
		}
		return seen{msg.searchText[sess.ID], msg.workingActivity[sess.ID], msg.expectedTurns[sess.ID]}
	}
	read := pass(true, 1)
	if !strings.Contains(read.search, "reading the poller") || read.activity == "" || read.turn != planModeTurn {
		t.Fatalf("the first capture read %+v; the test frame lost its search text, excerpt or plan footer", read)
	}
	kept := m.poller.paneSamples[sess.ID].reading
	if skipped := pass(false, 0); skipped != read {
		t.Fatalf("a skipped pane reported %+v, its capture %+v", skipped, read)
	}
	if again := pass(true, 1); again != read {
		t.Fatalf("recapturing the same screen reported %+v, the first capture %+v", again, read)
	}
	if now := m.poller.paneSamples[sess.ID].reading; !sameBacking(now.search, kept.search) {
		t.Fatal("recapturing the same screen read it again")
	}
	if err := m.tmux.SendKeys(sess.ID, "Typed Later"); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, sess.ID, "Typed Later")
	if changed := pass(true, 1); !strings.Contains(changed.search, "typed later") {
		t.Fatalf("a changed screen kept the old reading: %+v", changed)
	}
}

// What a pass pays per pane it did not recapture, over every recorded screen
// as the shipped claude and codex: "kept" reuses the sample's reading, and
// "read" takes it again, as every pass did before the reading was kept.
func BenchmarkReadingOfAPaneThatWasNotRecaptured(b *testing.B) {
	p, _ := shippedPoller(b)
	screens := slices.Collect(maps.Values(recordedScreens(b)))
	type pane struct {
		tool    string
		reading screenReading
	}
	var panes []pane
	for _, clean := range screens {
		for _, tool := range []string{"claude", "codex"} {
			panes = append(panes, pane{tool, p.readScreen(screenReading{}, tool, clean, widestRow(clean))})
		}
	}
	b.Run("kept", func(b *testing.B) {
		for b.Loop() {
			for _, pn := range panes {
				p.readScreen(pn.reading, pn.tool, pn.reading.of, pn.reading.width)
			}
		}
	})
	b.Run("read", func(b *testing.B) {
		for b.Loop() {
			for _, pn := range panes {
				p.readScreen(screenReading{}, pn.tool, pn.reading.of, pn.reading.width)
			}
		}
	})
}
