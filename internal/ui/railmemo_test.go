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

// focusedConversation is focusedFleet showing the working session's
// conversation, whose working row turns with the loader, and with no row on
// the rail starting, as the perf gate's board is.
func focusedConversation(tb testing.TB, n int) (*Model, string) {
	tb.Helper()
	m, id := focusedFleet(tb, n)
	m.conversation = &conversationView{}
	m.focusView = focusViewConversation
	for i := range m.rows {
		if m.rows[i].sess.Status == status.Starting {
			m.rows[i].sess.Status = status.Idle
		}
	}
	return m, id
}

// railOnlySession is the row of the session above the focused one. The
// focused session's name heads the pane too, so only this one is drawn by
// the rail alone.
func railOnlySession(tb testing.TB, m *Model) int {
	tb.Helper()
	for i := m.cursor - 1; i >= 0; i-- {
		if m.rows[i].isSession() {
			return i
		}
	}
	tb.Fatal("no session over the focused one")
	return -1
}

// railPair is two boards fed the same messages, one of which renders its
// rail afresh on every paint.
type railPair struct {
	t           *testing.T
	memo, fresh *Model
}

// step lands msg on both boards and asks each for a frame: a memo that
// outlives a change would show as a frame the fresh board does not paint.
// It reports whether the memo answered the rail.
func (p railPair) step(name string, msg tea.Msg) (string, bool) {
	p.t.Helper()
	p.memo.Update(msg)
	p.fresh.Update(msg)
	p.fresh.railMemo = railMemo{}
	before := p.memo.railMemo
	got, want := p.memo.frame(), p.fresh.frame()
	if got != want {
		p.t.Fatalf("%s: the memo's frame differs from a fresh rail's\n got: %q\nwant: %q", name, got, want)
	}
	return got, before.ok && p.memo.railMemo.at.Equal(before.at)
}

// TestRailMemoPaintsWhatAFreshRailWould lands the same messages on two boards,
// one of which renders its rail afresh on every paint, and asks for the same
// frame from both after each.
func TestRailMemoPaintsWhatAFreshRailWould(t *testing.T) {
	memo, id := focusedFleet(t, 120)
	fresh, _ := focusedFleet(t, 120)
	pair := railPair{t: t, memo: memo, fresh: fresh}
	hits := 0
	step := func(name string, msg tea.Msg) string {
		t.Helper()
		frame, hit := pair.step(name, msg)
		if hit {
			hits++
		}
		return frame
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

// TestRailMemoKeptThroughPaneOnlyMessages covers the messages a focused
// pane takes many times a second that change nothing on the rail: an
// unchanged token read, a scrolled region read coming back, and the loader's tick
// turning a conversation's working row. Each is answered from the memo until
// a row on the rail is starting, whose glyph turns with the loader.
func TestRailMemoKeptThroughPaneOnlyMessages(t *testing.T) {
	memo, id := focusedConversation(t, 120)
	fresh, _ := focusedConversation(t, 120)
	pair := railPair{t: t, memo: memo, fresh: fresh}
	for i := range 2 {
		pair.step("settle", previewMsg{sessID: id, preview: spinnerPane(i)})
	}
	hits := map[string]int{}
	for i := range 6 {
		for _, msg := range []tea.Msg{
			tokenUsageMsg{unchanged: true},
			focusScrollMsg{sessID: id, rows: memo.previewPaneHeight(), width: memo.previewPaneWidth(), block: spinnerPane(i), ok: true},
			startupTickMsg{},
		} {
			name := fmt.Sprintf("%T", msg)
			if _, hit := pair.step(name, msg); hit {
				hits[name]++
			}
		}
	}
	for _, name := range []string{"ui.tokenUsageMsg", "ui.focusScrollMsg", "ui.startupTickMsg"} {
		if hits[name] == 0 {
			t.Errorf("no %s was answered from the memo", name)
		}
	}
	if memo.startupPhase == 0 {
		t.Fatal("the loader never turned, so its tick kept nothing it could have changed")
	}
	starting := railOnlySession(t, memo)
	memo.rows[starting].sess.Status = status.Starting
	fresh.rows[starting].sess.Status = status.Starting
	for i := range len(startupFrames) {
		if _, hit := pair.step(fmt.Sprintf("starting tick %d", i), startupTickMsg{}); hit {
			t.Fatalf("starting tick %d was answered from the memo while a starting row's glyph turns", i)
		}
	}
}

// TestRailMemoDropsOnAnyOtherMessage covers the default: a message no handler
// vouched for repaints the rail, as does a paint no message came before.
func TestRailMemoDropsOnAnyOtherMessage(t *testing.T) {
	type unvouched struct{}
	m, id := focusedFleet(t, 60)
	next := railOnlySession(t, m)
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

// BenchmarkFocusPaneTick is a focused board taking the messages that move
// its content pane alone: the loader's tick turning a working conversation's
// row twelve times a second, and an unchanged token read landing in focus.
func BenchmarkFocusPaneTick(b *testing.B) {
	for _, bc := range []struct {
		name  string
		board func(testing.TB, int) (*Model, string)
		msg   func(*Model) tea.Msg
	}{
		{"loader", focusedConversation, func(*Model) tea.Msg { return startupTickMsg{} }},
		{"token", focusedFleet, func(m *Model) tea.Msg { return tokenUsageMsg{unchanged: true} }},
	} {
		b.Run(fmt.Sprintf("%s/n=%d/200x50", bc.name, fleetSize), func(b *testing.B) {
			m, id := bc.board(b, fleetSize)
			m.Update(previewMsg{sessID: id, preview: spinnerPane(0)})
			_ = m.frame()
			b.ReportAllocs()
			b.ResetTimer()
			cpu, _ := processCPU()
			for i := 0; i < b.N; i++ {
				m.Update(bc.msg(m))
				_ = m.frame()
			}
			reportCPU(b, cpu)
		})
	}
}
