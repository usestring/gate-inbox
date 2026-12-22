package ui

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A row the pane filled runs on into the next one; any other row ended where
// the program ended it.
func TestPaneSearchTextJoinsTheRowsThePaneWrapped(t *testing.T) {
	for _, tc := range []struct {
		name, clean string
		width       int
		want        string
	}{
		{"wrapped mid-word", "abcdefghijklmnop db-\nprimary-07\n", 20, "abcdefghijklmnop db-primary-07\n"},
		{"folded as well", "ABCDEFGHIJKLMNOP DB-\nPRIMARY-07\n", 20, "abcdefghijklmnop db-primary-07\n"},
		{"wrapped twice", "aaaaaaaaaa\nbbbbbbbbbb\ncc\nnext\n", 10, "aaaaaaaaaabbbbbbbbbbcc\nnext\n"},
		{"ended short", "xy\nzz\n", 20, "xy\nzz\n"},
		{"ended one cell short", "abcdefghijklmnopqrs\ntail\n", 20, "abcdefghijklmnopqrs\ntail\n"},
		{"wide characters fill it", "中文中文中文中文中文\n字\n", 20, "中文中文中文中文中文字\n"},
		{"more bytes than cells but short", "中文中文中文中\n字\n", 20, "中文中文中文中\n字\n"},
		{"a rule fills it", "──────────\nnext\n", 10, "──────────next\n"},
		{"a rule one cell short", "─────────\nnext\n", 10, "─────────\nnext\n"},
		{"full last row", "0123456789\n", 10, "0123456789\n"},
		{"full last row without a newline", "0123456789", 10, "0123456789"},
		{"width not read", "abcdefghijklmnop db-\nprimary-07\n", 0, "abcdefghijklmnop db-\nprimary-07\n"},
		{"empty", "", 20, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := paneSearchText(tc.clean, tc.width); got != tc.want {
				t.Fatalf("paneSearchText(%q, %d) = %q, want %q", tc.clean, tc.width, got, tc.want)
			}
		})
	}
}

// Joining takes a newline out and nothing else, so whatever one row matched
// it still matches. Every recorded screen at its narrowest possible width is
// the most joining a screen can get.
func TestJoiningKeepsEveryRowMatchable(t *testing.T) {
	screens := recordedScreens(t)
	joined := 0
	for _, path := range slices.Sorted(maps.Keys(screens)) {
		clean := screens[path]
		search := paneSearchText(clean, widestRow(clean))
		if strings.Count(search, "\n") < strings.Count(clean, "\n") {
			joined++
		}
		for _, row := range strings.Split(strings.ToLower(clean), "\n") {
			if !strings.Contains(search, row) {
				t.Fatalf("%s: row %q is gone from the search text", path, row)
			}
		}
	}
	if joined == 0 {
		t.Fatal("no recorded screen had a row to join; the test proves nothing")
	}
}

// The rune count is a shortcut to the measure, so it has to give the measure's
// answer for every row a recorded screen holds, at its own width and either
// side of it, and for every character it counts as one cell.
func TestFillsWidthAgreesWithTheMeasure(t *testing.T) {
	for r := '─'; r <= '▟'; r++ {
		if w := ansi.StringWidth(string(r)); w != 1 {
			t.Fatalf("%q (%U) measures %d cells, and fillsWidth counts it as one", r, r, w)
		}
	}
	screens := recordedScreens(t)
	for _, path := range slices.Sorted(maps.Keys(screens)) {
		for _, row := range strings.Split(screens[path], "\n") {
			cells := ansi.StringWidth(row)
			for _, width := range []int{cells - 1, cells, cells + 1} {
				if width > 0 && fillsWidth(row, width) != (cells >= width) {
					t.Fatalf("%s: fillsWidth(%q, %d) = %v, but the row measures %d cells",
						path, row, width, !(cells >= width), cells)
				}
			}
		}
	}
}

// What building the search text costs a pass, per changed screen, over every
// recorded screen: "widest" puts each screen in a pane as wide as its widest
// row, so every row that reaches it is joined; "wider" gives it one more
// cell, so the rows are measured and nothing is joined.
func BenchmarkPaneSearchText(b *testing.B) {
	screens := slices.Collect(maps.Values(recordedScreens(b)))
	widths := make([]int, len(screens))
	for i, clean := range screens {
		widths[i] = widestRow(clean)
	}
	for _, extra := range []struct {
		name  string
		cells int
	}{{"widest", 0}, {"wider", 1}} {
		b.Run(extra.name, func(b *testing.B) {
			for b.Loop() {
				for i, clean := range screens {
					paneSearchText(clean, widths[i]+extra.cells)
				}
			}
		})
	}
}
