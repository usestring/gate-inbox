package textfmt_test

import (
	"testing"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

// widthRows are the shapes of row the board measures that are not plain ASCII:
// a rail entry, whose guides and glyphs each stand next to a space; a rule and
// a bar, which are a glyph run with no ASCII between; and captured pane text in
// a wide script.
var widthRows = []struct{ name, row string }{
	{"rail", "\x1b[38;5;61m│  ├─ \x1b[0m◐ agent-session-42 \x1b[2m· claude · 3h\x1b[0m"},
	{"rule", "\x1b[2m────────────────────────────────────────────────────────────\x1b[0m"},
	{"bar", "\x1b[32m██████████████▌\x1b[0m░░░░░░░░░░ 58%"},
	{"cjk", "日本語のテキストを表示する長い行です。全角文字が続きます。"},
}

func BenchmarkWidth(b *testing.B) {
	for _, row := range widthRows {
		b.Run(row.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				textfmt.Width(row.row)
			}
		})
	}
}
