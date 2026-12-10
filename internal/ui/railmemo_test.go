package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/status"
)

// focusedFleet is a fleet with the focus view open on a working session a
// third of the way down the rail, as the perf gate's board is.
func focusedFleet(tb testing.TB, n int) (*Model, string) {
	tb.Helper()
	m := fleetModel(tb, n, 200, 50)
	for i, row := range m.rows {
		if row.isSession() && row.sess.Status == status.Working && i > len(m.rows)/3 {
			m.placeCursor(i)
			break
		}
	}
	m.mode = modeFocus
	sess, ok := m.selected()
	if !ok {
		tb.Fatal("no session under the cursor")
	}
	return m, sess.ID
}

// TestRailMemoPaintsWhatAFreshRailWould lands the same messages on two boards,
// one of which renders its rail afresh on every paint, and asks for the same
// frame from both after each: a memo that outlives a change would show as a
// frame the fresh board does not paint.
func TestRailMemoPaintsWhatAFreshRailWould(t *testing.T) {
	memo, id := focusedFleet(t, 120)
	fresh, _ := focusedFleet(t, 120)
	hits := 0
	step := func(name string, msg tea.Msg) string {
		t.Helper()
		memo.Update(msg)
		fresh.Update(msg)
		fresh.railMemo = railMemo{}
		before := memo.railMemo
		got, want := memo.frame(), fresh.frame()
		if got != want {
			t.Fatalf("%s: the memo's frame differs from a fresh rail's\n got: %q\nwant: %q", name, got, want)
		}
		if before.ok && memo.railMemo.at.Equal(before.at) {
			hits++
		}
		return got
	}
	step("first", previewMsg{sessID: id, preview: spinnerPane(0)})
	for i := 1; i < 20; i++ {
		step(fmt.Sprintf("capture %d", i), previewMsg{sessID: id, preview: spinnerPane(i)})
		step(fmt.Sprintf("tick %d", i), activityTickMsg{})
	}
	if hits == 0 {
		t.Fatal("no capture was answered from the memo")
	}
	// A run of keys the pane never echoes marks it deaf, which its rail
	// entry shows: the capture that marks it must not be answered stale.
	var frame string
	for i := 0; i < deafKeyRun; i++ {
		frame = step(fmt.Sprintf("deaf chase %d", i), previewMsg{sessID: id, preview: spinnerPane(19), chase: true})
	}
	if !strings.Contains(frame, deafGlyph()) {
		t.Fatal("the deaf pane's rail entry was never drawn deaf")
	}
	// A frame that paints the pane again clears the deaf glyph.
	frame = step("undeafen", previewMsg{sessID: id, preview: spinnerPane(20)})
	if strings.Contains(frame, deafGlyph()) {
		t.Fatal("a pane that answered was still drawn deaf on the rail")
	}
}

// TestRailMemoDropsOnAnyOtherMessage covers the default: a message no handler
// vouched for repaints the rail, as does a paint no message came before.
func TestRailMemoDropsOnAnyOtherMessage(t *testing.T) {
	type unvouched struct{}
	m, id := focusedFleet(t, 60)
	// The focused session's name heads the pane too, so the row renamed here
	// is the one above it, which only the rail draws.
	next := -1
	for i := m.cursor - 1; i >= 0; i-- {
		if m.rows[i].isSession() {
			next = i
			break
		}
	}
	if next < 0 {
		t.Fatal("no session over the focused one")
	}
	rename := func(name string) { m.rows[next].sess.Name = name }
	capture := 0
	land := func() {
		capture++
		m.Update(previewMsg{sessID: id, preview: spinnerPane(capture)})
	}
	// Two captures settle the window's anchor, after which a capture is
	// answered from the memo.
	for range 2 {
		land()
		_ = m.frame()
	}
	built := m.railMemo.at
	land()
	_ = m.frame()
	if !m.railMemo.at.Equal(built) {
		t.Fatal("a capture with nothing else changed rebuilt the rail")
	}
	rename("Qx7a")
	if frame := m.frame(); !strings.Contains(frame, "Qx7a") {
		t.Fatal("a paint with no message before it answered from the memo")
	}
	land()
	_ = m.frame()
	rename("Qx7b")
	m.Update(unvouched{})
	if frame := m.frame(); !strings.Contains(frame, "Qx7b") {
		t.Fatal("a message nobody vouched for kept the rail memo")
	}
	land()
	_ = m.frame()
	rename("Qx7c")
	land()
	m.railMemo.at = m.railMemo.at.Add(-frameReuseWindow)
	if frame := m.frame(); !strings.Contains(frame, "Qx7c") {
		t.Fatal("a memo older than frameReuseWindow answered the rail")
	}
}

// BenchmarkFocusCaptureFrame is BenchmarkFocusSpinnerFrame with each capture
// landing the way the board receives it, as a previewMsg through Update, so
// what the frame may keep from the last one counts.
func BenchmarkFocusCaptureFrame(b *testing.B) {
	for _, n := range []int{fleetSize, 200} {
		b.Run(fmt.Sprintf("n=%d/200x50", n), func(b *testing.B) {
			m, id := focusedFleet(b, n)
			frames := make([]tea.Msg, 60)
			for i := range frames {
				frames[i] = previewMsg{sessID: id, preview: spinnerPane(i)}
			}
			m.Update(frames[0])
			_ = m.frame()
			b.ReportAllocs()
			b.ResetTimer()
			cpu, _ := processCPU()
			for i := 0; i < b.N; i++ {
				m.Update(frames[i%len(frames)])
				_ = m.frame()
			}
			reportCPU(b, cpu)
		})
	}
}
