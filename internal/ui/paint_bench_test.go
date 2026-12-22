package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
)

// spinnerPane is a focused Claude pane mid-turn the way the perf gate's
// working stand-in (app/testdata/fleetagent.sh) draws it: tool calls, then
// spinner rows whose glyph and counters move on every capture, then the
// input box ruled across the pane.
func spinnerPane(frame int) string {
	const cols = 116
	var b strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&b, "⏺ Read(src/file_%d.go)\n  ⎿  Read %d lines\n\n", i, 37*i)
	}
	// Rows the pane has scrolled past stay put; only the live spinner row,
	// the last of them, moves between two captures.
	glyphs := []string{"✻", "✳", "✶", "✽", "✢", "·"}
	for i := 0; i < 10; i++ {
		tick := i * 7
		if i == 9 {
			tick = frame
		}
		fmt.Fprintf(&b, "%s Zigzagging… (%ds · ↓ %d.%dk tokens · esc to interrupt)\n\n",
			glyphs[tick%len(glyphs)], 90+tick/10, 24+tick/40, tick%10)
	}
	rule := strings.Repeat("─", cols)
	b.WriteString(rule + "\n❯ \n" + rule + "\n  ? for shortcuts")
	return b.String()
}

// BenchmarkFocusSpinnerFrame is the perf gate's frame: the focus view open on
// a working pane whose spinner repaints on every capture, beside a rail of a
// couple of hundred rows. Each iteration lands a new capture, so nothing can
// answer from the last frame, and paints it -- the work the board does about
// twenty-five times a second under the gate's load.
func BenchmarkFocusSpinnerFrame(b *testing.B) {
	for _, n := range []int{fleetSize, 200} {
		b.Run(fmt.Sprintf("n=%d/200x50", n), func(b *testing.B) {
			m := focusedFleetModel(b, n)
			frames := make([]string, 60)
			for i := range frames {
				frames[i] = spinnerPane(i)
			}
			m.preview = frames[0]
			_ = m.frame()
			b.ReportAllocs()
			b.ResetTimer()
			cpu, _ := processCPU()
			for i := 0; i < b.N; i++ {
				m.preview = frames[i%len(frames)]
				_ = m.frame()
			}
			reportCPU(b, cpu)
		})
	}
}

// BenchmarkFocusCaret is the caret View hands the terminal for a capture that
// has not moved since the last frame, which is every reused frame's case.
func BenchmarkFocusCaret(b *testing.B) {
	m := focusedFleetModel(b, fleetSize)
	m.preview = spinnerPane(0)
	_ = m.frame()
	// The input row, two above the pane's last.
	m.pane.cursor = paneCursor{x: 2, y: strings.Count(m.preview, "\n") - 2, ok: true}
	if m.terminalCaret() == nil {
		b.Fatal("the focused pane drew no caret")
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = m.terminalCaret()
	}
}

// BenchmarkFocusTopRule is the focused frame's top rule: the ring's titled
// edge over the content and the rail's run beside it, on every paint.
func BenchmarkFocusTopRule(b *testing.B) {
	m := focusedFleetModel(b, fleetSize)
	m.preview = spinnerPane(0)
	_ = m.frame()
	if !m.pane.box.ok {
		b.Fatal("the focused frame drew no pane box")
	}
	leftWidth, _ := m.splitWidths()
	b.ReportAllocs()
	for b.Loop() {
		_ = m.topRule(leftWidth+1, m.width)
	}
}

// focusedFleetModel is a 200x50 board of n sessions with the focus view on a
// working session, as the gate's is.
func focusedFleetModel(b *testing.B, n int) *Model {
	m := fleetModel(b, n, 200, 50)
	for i, row := range m.rows {
		if row.isSession() && row.sess.Status == status.Working && i > len(m.rows)/3 {
			m.placeCursor(i)
			break
		}
	}
	m.mode = modeFocus
	return m
}

// BenchmarkListFooter is the list legend with the default snippets, the set a
// board runs with until its operator writes their own. A focused paint
// renders it to size its own footer by.
func BenchmarkListFooter(b *testing.B) {
	m := fleetModel(b, fleetSize, 200, 50)
	m.snips = snippets.Set{Snippets: snippets.Defaults()}
	if !strings.Contains(m.listFooter(), m.snips.Snippets[0].Title()) {
		b.Fatal("the footer drew no snippet tier")
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = m.listFooter()
	}
}

// reportCPU adds the process CPU spent since start, per op, as cpu-ns/op.
// A shared machine's load stretches wall time per op; the CPU an op burns,
// garbage collection included, holds still.
func reportCPU(b *testing.B, start time.Duration) {
	now, _ := processCPU()
	b.ReportMetric(float64(now-start)/float64(b.N), "cpu-ns/op")
}
