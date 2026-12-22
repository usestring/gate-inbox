package ui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// What counts as a row turning in place, and what does not. See turningRow.
func TestTurningRowIsOneRowAtOneWidth(t *testing.T) {
	const above, below = "⏺ Read(src/a.go)\n  ⎿  Read 37 lines\n", "\n────\n❯ \n────"
	spin := func(row string) string { return above + row + below }
	tests := []struct {
		name     string
		was, now string
		row      int
		want     bool
	}{
		{"a spinner glyph turns", spin("✻ Zigzagging… (3s)"), spin("✳ Zigzagging… (3s)"), 2, true},
		{"a timer and a token count tick over", spin("✻ Zigzagging… (3s · ↓ 1.2k)"), spin("✶ Zigzagging… (4s · ↓ 1.3k)"), 2, true},
		{"a shimmer recolours a word", spin("\x1b[38;5;174mZig\x1b[0mzagging"), spin("Zig\x1b[38;5;174mzag\x1b[0mging"), 2, true},
		{"trailing blanks are not width", spin("✻ Zigzagging…"), spin("✻ Zigzagging…   "), 2, true},
		{"text appended to the row is writing", spin("⏺ The change"), spin("⏺ The change is on"), 2, false},
		{"a timer that grows a digit is not the same width", spin("✻ (9s)"), spin("✻ (10s)"), 2, false},
		{"two rows changed", "a\nb\nc", "x\nb\ny", 0, false},
		{"a row appended", "a\nb", "a\nb\nc", 0, false},
		{"nothing changed", "a\nb", "a\nb", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row, ok := turningRow(tt.was, tt.now)
			if ok != tt.want || (ok && row != tt.row) {
				t.Fatalf("turningRow = (%d, %v), want (%d, %v)", row, ok, tt.row, tt.want)
			}
		})
	}
}

// A turning pane is probed, not captured: only a moved caret or history, or
// the ticker interval running out, earns the capture.
func TestShouldCaptureATurningPaneOnlyWhenItMoved(t *testing.T) {
	last := paneFacts{cursorX: 2, cursorY: 40, cursorOK: true, historySize: 300}
	probe := func(mut func(*paneFacts)) paneFacts {
		f := last
		f.activity, f.activityOK = 100, true
		if mut != nil {
			mut(&f)
		}
		return f
	}
	ticker := captureGate{sinceSec: 100, ticker: true, last: last}
	due := ticker
	due.due = true
	tests := []struct {
		name  string
		gate  captureGate
		facts paneFacts
		want  bool
	}{
		{"only the spinner moved", ticker, probe(nil), false},
		{"the ticker interval ran out", due, probe(nil), true},
		{"output scrolled the history", ticker, probe(func(f *paneFacts) { f.historySize++ }), true},
		{"output moved the caret", ticker, probe(func(f *paneFacts) { f.cursorY-- }), true},
		{"the pane claimed the mouse", ticker, probe(func(f *paneFacts) { f.paneMouse = true }), true},
		{"a probe that failed reads as moved", ticker, paneFacts{}, true},
		{"a quiet pane is not captured even when due", captureGate{sinceSec: 101, ticker: true, due: true, last: last},
			probe(nil), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldCapture(tt.gate, tt.facts); got != tt.want {
				t.Fatalf("shouldCapture = %v, want %v", got, tt.want)
			}
		})
	}
}

// The run that turns the probe on, and everything that turns it off again.
func TestATurningPaneStopsForcingItsStreamingCapture(t *testing.T) {
	const id = "ticker"
	frame := func(glyph string) string { return "⏺ Read(a.go)\n" + glyph + " Zigzagging…\n❯ " }
	land := func(m *Model, preview string, chase, factsSame bool) {
		m.noteTicker(previewMsg{sessID: id, preview: preview, chase: chase}, preview != m.preview, factsSame)
		m.preview = preview
	}
	m := &Model{mode: modeFocus, focusCaptureFor: id, focusRepaintAt: time.Now()}
	m.preview = frame("✻")
	if m.captureGate(id).ticker || !m.captureGate(id).force {
		t.Fatal("a streaming pane with no turning run must be force-captured")
	}
	land(m, frame("✳"), false, true)
	if m.focusTicking(id) {
		t.Fatal("one turned frame is not yet a run")
	}
	land(m, frame("✳"), false, true) // an unchanged frame neither counts nor breaks
	land(m, frame("✶"), false, true)
	gate := m.captureGate(id)
	if gate.force || !gate.ticker {
		t.Fatalf("a spinner turning twice on one row: gate %+v, want a probe", gate)
	}

	for _, tc := range []struct {
		name  string
		apply func(m *Model)
	}{
		{"a frame that changed another row", func(m *Model) { land(m, "⏺ Read(b.go)\n✽ Zigzagging…\n❯ ", false, true) }},
		{"a frame whose caret moved", func(m *Model) { land(m, frame("✽"), false, false) }},
		{"a chase's frame", func(m *Model) { land(m, frame("✽"), true, true) }},
		{"a keystroke", func(m *Model) { m.noteFocusActivity() }},
		{"a wheel notch", func(m *Model) { m.noteFocusWheel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := *m
			tc.apply(&c)
			if gate := c.captureGate(id); !gate.force {
				t.Fatalf("after %s the gate still probes: %+v", tc.name, gate)
			}
		})
	}
	if m.focusTicking("another pane") {
		t.Fatal("a run belongs to the pane it was seen on")
	}
}

// A focused agent thinking under a spinner is the board's commonest focused
// pane, and before this it was captured, and its whole frame redrawn, at the
// streaming rate. Output it prints between turns of the spinner must still
// land at the streaming rate, not at the ticker's.
func TestATurningPaneIsProbedAndItsOutputStillLandsPromptly(t *testing.T) {
	skipUnderShort(t)
	dir := t.TempDir()
	cue := filepath.Join(dir, "print")
	// A 20 Hz spinner on the last row; whenever the test drops the cue
	// file, one line of output is printed above it, the way a finished
	// tool call scrolls in over Claude Code's spinner.
	// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
	script := `i=0; while :; do i=$((i+1)); ` +
		`if [ -f ` + cue + ` ]; then n=$(cat ` + cue + `); rm -f ` + cue + `; printf '\r\033[Koutput %s\n' "$n"; fi; ` +
		`printf '\r%s thinking' "$((i % 4))"; sleep 0.05; done`
	m, _, _ := adoptedFocus(t, "sh -c '"+strings.ReplaceAll(script, "'", `'\''`)+"'")
	time.Sleep(500 * time.Millisecond)
	m.focusActiveAt, m.focusTypedAt, m.focusWheelAt = time.Time{}, time.Time{}, time.Time{}

	rates := focusForkRate(t, m, 3*time.Second, 0, nil)
	t.Logf("turning pane: %.1f capture-pane/s %v", rates["capture-pane"], rates)
	if !m.focusTicking(m.focusTickerFor) {
		t.Fatal("a pane turning one row at 20 Hz was never recognised as turning")
	}
	if got, ceiling := rates["capture-pane"], 1/focusIntervalTicker.Seconds()+3; got > ceiling {
		t.Fatalf("a turning pane was captured %.1f/s, over %.1f: the probe is not holding the capture back", got, ceiling)
	}

	var lags []time.Duration
	for n := range 5 {
		want := "output " + string(rune('A'+n))
		if err := os.WriteFile(cue, []byte(want[len("output "):]), 0o644); err != nil {
			t.Fatal(err)
		}
		dropped := time.Now()
		if !runFocusUntil(m, 2*time.Second, func() bool { return strings.Contains(m.preview, want) }) {
			t.Fatalf("%q never reached the screen", want)
		}
		lags = append(lags, time.Since(dropped))
		// Let the spinner win the pane back, so each cue is measured from
		// the turning state rather than from the stream its own line began.
		runFocusUntil(m, 3*time.Second, func() bool { return m.focusTicking(m.focusTickerFor) })
	}
	sort.Slice(lags, func(i, j int) bool { return lags[i] < lags[j] })
	// Logged rather than asserted: an elapsed-time bound fails on a loaded
	// runner, and the rule it would stand for -- a moved caret or history
	// captures on the next tick -- is pinned without a clock by
	// TestShouldCaptureATurningPaneOnlyWhenItMoved. On the development box
	// these sit at 40-85ms: the pane's own 50ms loop plus one probe tick.
	t.Logf("output lag from a turning pane: %v", lags)
}

// runFocusUntil is focusForkRate's event loop without the counting: it runs
// the model until done reports true or window passes, and says which.
func runFocusUntil(m *Model, window time.Duration, done func() bool) bool {
	msgs := make(chan tea.Msg, 4096)
	var exec func(tea.Cmd)
	exec = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		go func() {
			switch msg := cmd().(type) {
			case nil:
			case tea.BatchMsg:
				for _, sub := range msg {
					exec(sub)
				}
			default:
				select {
				case msgs <- msg:
				default:
				}
			}
		}()
	}
	m.focusCapturing = false
	exec(m.previewTick())
	deadline := time.After(window)
	for !done() {
		select {
		case <-deadline:
			return false
		case msg := <-msgs:
			updated, cmd := m.Update(msg)
			*m = *updated.(*Model)
			exec(cmd)
		}
	}
	return true
}

// What noteTicker adds to every changed frame of the focused pane: one walk
// of two captures, row against row. A frame the size of a full-screen pane,
// coloured the way capture-pane -e returns one, with the spinner row turning.
func BenchmarkTurningRow(b *testing.B) {
	var rows []string
	for i := range 60 {
		rows = append(rows, "\x1b[38;5;246m⏺\x1b[0m Read(src/internal/file_"+strings.Repeat("x", i%40)+".go) \x1b[2m⎿ Read 37 lines\x1b[0m")
	}
	was := strings.Join(append(rows[:50:50], "✻ Zigzagging… (12s · ↓ 1.2k tokens · esc to interrupt)"), "\n")
	now := strings.Join(append(rows[:50:50], "✳ Zigzagging… (13s · ↓ 1.3k tokens · esc to interrupt)"), "\n")
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := turningRow(was, now); !ok {
			b.Fatal("a turning spinner row was not read as turning")
		}
	}
}
