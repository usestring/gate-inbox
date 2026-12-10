package ui

import (
	"fmt"
	"strings"
	"testing"
)

// scrollingCapture is a capture of an agent mid-turn whose output has
// scrolled up by shift rows: colored rows, a wide-rune row, a row carrying a
// sequence that would clear the board and a control byte, and a tab.
func scrollingCapture(shift, rows int) []string {
	capture := make([]string, rows)
	for i := range capture {
		n := i + shift
		switch n % 4 {
		case 0:
			capture[i] = fmt.Sprintf("\x1b[38;5;240m●\x1b[0m Read(src/file_%d.go)", n)
		case 1:
			capture[i] = fmt.Sprintf("  \x1b[38;5;240m└\x1b[0m  Read %d lines\x1b[K", 37*n)
		case 2:
			capture[i] = fmt.Sprintf("全角の行 %d\a\tdone", n)
		}
	}
	return capture
}

// BenchmarkPanePaint is the focused pane's rows alone, with the caret lit, as
// a busy agent's captures land: in spinner one row moves between captures,
// and in scrolling each capture has scrolled the last up by a row.
func BenchmarkPanePaint(b *testing.B) {
	const width, height = 140, 48
	scrolling := func(i int) string {
		return strings.Join(scrollingCapture(i, height), "\n") + "\n"
	}
	for _, bc := range []struct {
		name string
		pane func(int) string
	}{
		{"spinner", spinnerPane},
		{"scrolling", scrolling},
	} {
		b.Run(bc.name, func(b *testing.B) {
			frames := make([]string, 60)
			for i := range frames {
				frames[i] = bc.pane(i)
			}
			m := &Model{mode: modeFocus, cursorOn: true}
			m.pane.cursor = paneCursor{x: 2, y: height - 1, ok: true}
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				m.preview = frames[i%len(frames)]
				_ = m.previewLines(width, height, "")
			}
		})
	}
}
