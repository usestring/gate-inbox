package ui

import (
	"strings"
	"testing"
)

// TestPaintMemoAnswersLikePaint holds the memo to paint's own answer on a
// miss, on a hit from this frame, on a hit from the last frame, and once the
// row has aged out, over the rows paint treats differently: resets of both
// spellings, a return to the default background, wide runes, a row that has
// to be cut, and the unfilled form.
func TestPaintMemoAnswersLikePaint(t *testing.T) {
	rows := []string{
		"",
		"plain row",
		"\x1b[38;2;1;2;3mstyled\x1b[0m after",
		"\x1b[38;2;1;2;3mshort\x1b[m reset",
		"agent \x1b[49moutput\x1b[41m red",
		"wide 漢字 and 🙂 runes",
		strings.Repeat("too long ", 20),
		"\x1b[1mbold\x1b[0m" + strings.Repeat("x", 300),
	}
	widths := []int{0, 1, 12, 40, 200}
	fills := []string{"", "#000000", "#1e1e2e"}
	var memo paintMemo
	check := func(when string) {
		t.Helper()
		for _, s := range rows {
			for _, w := range widths {
				for _, bg := range fills {
					if got, want := memo.paint(s, w, bg), paint(s, w, bg); got != want {
						t.Fatalf("%s: paint(%q, %d, %q)\n got: %q\nwant: %q", when, s, w, bg, got, want)
					}
				}
			}
		}
	}
	check("miss")
	check("this frame")
	memo.turn()
	check("last frame")
	memo.turn()
	memo.turn()
	check("aged out")
	var none *paintMemo
	if got, want := none.paint(rows[2], 40, "#000000"), paint(rows[2], 40, "#000000"); got != want {
		t.Fatalf("nil memo: got %q, want %q", got, want)
	}
}

// TestWarmFramesMatchColdFrames is the claim the goldens cannot make on their
// own: they paint each case once, with an empty memo. Here every golden case
// is painted, changed and painted again, and each frame painted over the
// memo the frames before it left is compared with the same state painted
// with an empty one.
func TestWarmFramesMatchColdFrames(t *testing.T) {
	changes := []struct {
		name  string
		apply func(m *Model)
	}{
		{"again", func(m *Model) {}},
		{"down", func(m *Model) { m.moveCursor(1) }},
		{"down twice", func(m *Model) { m.moveCursor(1); m.moveCursor(1) }},
		{"up", func(m *Model) { m.moveCursor(-1) }},
		{"renamed", func(m *Model) {
			if len(m.sessions) > 0 {
				m.sessions[0].Name = "renamed by the test"
				m.rebuildRows()
			}
		}},
		{"comfortable", func(m *Model) { m.comfortableRows = !m.comfortableRows }},
		// The fixtures have no store for a resize message to record the
		// size in, and the frame reads only these two.
		{"narrower", func(m *Model) { m.width -= 7 }},
		{"shorter", func(m *Model) { m.height -= 3 }},
		{"theme", func(m *Model) { applyTheme(themes[themeIndex("tokyo night")]) }},
		{"theme back", func(m *Model) { applyTheme(themes[themeIndex(defaultTheme)]) }},
	}
	t.Cleanup(func() { applyTheme(themes[themeIndex(defaultTheme)]) })
	for _, c := range append(goldenCases(), lineageCases()...) {
		t.Run(c.name, func(t *testing.T) {
			applyTheme(themes[themeIndex(defaultTheme)])
			m := c.build(t)
			_ = m.frame()
			for _, change := range changes {
				change.apply(m)
				warm := m.frame()
				memo := m.paintMemo
				m.paintMemo = paintMemo{}
				cold := m.frame()
				m.paintMemo = memo
				if warm != cold {
					t.Fatalf("after %s the memo changed the frame\nwarm: %q\ncold: %q", change.name, warm, cold)
				}
			}
		})
	}
}

// TestPaintMemoHoldsTwoFrames walks the cursor down a full board, which
// changes rows on every frame, and holds the memo to the rows of the last
// frame once a frame is done. It logs what that costs in memory beside the
// frame itself.
func TestPaintMemoHoldsTwoFrames(t *testing.T) {
	m := fleetModel(t, fleetSize, 200, 50)
	if m.paints() != nil {
		t.Fatal("a row painted outside a frame was handed the memo")
	}
	held, frameBytes := 0, 0
	for step := 0; step < 60; step++ {
		m.moveCursor(1)
		frame := m.frame()
		if len(m.paintMemo.cur) != 0 {
			t.Fatalf("step %d: %d rows left in the frame being built after it was done", step, len(m.paintMemo.cur))
		}
		// Every row of a frame is painted at least once inside its column and
		// once across the frame, and the rail's rows once more; anything past
		// four rows per screen line is a frame's rows that were never let go.
		if limit := 4 * m.height; len(m.paintMemo.prev) > limit {
			t.Fatalf("step %d: memo holds %d rows, over %d for one %d-line frame", step, len(m.paintMemo.prev), limit, m.height)
		}
		bytes := 0
		for key, out := range m.paintMemo.prev {
			bytes += len(key.s) + len(key.bg) + len(out)
		}
		held, frameBytes = max(held, bytes), max(frameBytes, len(frame))
	}
	if m.paints() != nil {
		t.Fatal("the memo outlived the frame that held it")
	}
	t.Logf("memo holds at most %d bytes between frames; a frame is %d bytes", held, frameBytes)
}
