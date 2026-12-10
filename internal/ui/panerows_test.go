package ui

import (
	"strings"
	"testing"
)

// TestPaneRowsPaintAsWithoutTheMemo paints a pane through the run of
// captures and states the memo has to see past: rows scrolling up, the caret
// lighting a row the memo already holds unlit and going out again, a
// selection dragged over held rows, and a narrower column. Every paint must
// match the same paint from an empty memo, and a paint with the caret lit or
// a selection up must draw some row other than its plain paint.
func TestPaneRowsPaintAsWithoutTheMemo(t *testing.T) {
	m := paneAt(t, scrollingCapture(0, 10)...)
	m.cursorOn = false
	m.pane.cursor = paneCursor{x: 3, y: 4, ok: true}
	width := 40
	steps := []struct {
		name   string
		marked bool
		move   func()
	}{
		{"first paint", false, func() {}},
		{"same capture", false, func() {}},
		{"scrolled one row", false, func() { m.preview = strings.Join(scrollingCapture(1, 10), "\n") + "\n" }},
		{"scrolled again", false, func() { m.preview = strings.Join(scrollingCapture(2, 10), "\n") + "\n" }},
		{"caret lit", true, func() { m.cursorOn = true }},
		{"caret moved", true, func() { m.pane.cursor.x = 30 }},
		{"caret out", false, func() { m.cursorOn = false }},
		{"selection", true, func() {
			press(m, m.pane.box.x+2, m.pane.box.y+1)
			drag(m, m.pane.box.x+12, m.pane.box.y+3)
		}},
		{"selection cleared", false, func() { m.sel = focusSelection{} }},
		{"narrower", false, func() { width = 12 }},
		{"wider", false, func() { width = 40 }},
	}
	held := 0
	for _, step := range steps {
		step.move()
		got := m.previewLines(width, 10, "")
		rows := paneExact(m.preview, 10, width, m.paneCaretRow())
		plain := 0
		for i, raw := range rows {
			if got[i].text == previewLine(raw, width) {
				plain++
			}
		}
		if marked := plain < len(rows); marked != step.marked {
			t.Errorf("%s: %d of %d rows painted plain, so marked is %v, want %v", step.name, plain, len(rows), marked, step.marked)
		}
		memo := m.paneRows
		m.paneRows = paneRowMemo{}
		want := m.previewLines(width, 10, "")
		m.paneRows = memo
		if len(got) != len(want) {
			t.Fatalf("%s: %d rows, %d from an empty memo", step.name, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: row %d is %q, from an empty memo %q", step.name, i, got[i].text, want[i].text)
			}
		}
		held = max(held, len(m.paneRows.last)+len(m.paneRows.this))
	}
	if held == 0 || held > 2*10 {
		t.Fatalf("the memo held %d rows at most; it should hold some and never more than two paints' 20", held)
	}
}
