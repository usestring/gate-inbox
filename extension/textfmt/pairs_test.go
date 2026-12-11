package textfmt

import (
	"math/rand"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// pairRunes holds runes of every grapheme-break kind the segmenter tells
// apart, plus the rail's own glyphs. The pair tests stand each before every
// other, so each rule that can join or split two characters is met.
var pairRunes = []rune{
	// Other: printable ASCII, Latin, the rail's guides, glyphs and bars,
	// braille, wide CJK and fullwidth forms, private use, unassigned,
	// noncharacters and the last code point.
	'a', ' ', '~', 0xA0, 0xB0, 0xE9, 0x2026, 0x2500, 0x2502, 0x256D, 0x25D0,
	0x2588, 0x258C, 0x2591, 0x280B, 0x3002, 0x65E5, 0xFF21, 0xE000, 0x378,
	0xFFFE, 0x10FFFF,
	// Control past ASCII: C1, soft hyphen, zero-width space, line separator,
	// U+FEFF, a language tag.
	0x85, 0xAD, 0x200B, 0x2028, 0xFEFF, 0xE0001,
	// Extend, with the Indic conjunct Extend and Linker kinds among them.
	0x301, 0x20E3, 0xFE0E, 0xFE0F, 0x200C, 0xFF9E, 0x1F3FB, 0xE0020, 0x93C, 0x94D,
	0x200D,           // ZWJ
	0x1F1EC, 0x1F1E7, // Regional indicators
	0x600, 0x6DD, 0xD4E, 0x110BD, // Prepend
	0x903, 0x93E, 0xE33, // SpacingMark
	0x1100, 0x1161, 0x11A8, 0xAC00, 0xAC01, // Hangul L, V, T, LV, LVT
	0xA9, 0x2764, 0x2B50, 0x1F44D, 0x1F469, 0x1F642, // Extended_Pictographic
	0x915, 0x995, // Indic conjunct consonants
	0xFFFD, // valid UTF-8 that decodes as RuneError
}

// pairTails follow a pair. Each one starts something a rule could join the
// pair's second character to: an extender, a ZWJ and an emoji, a regional
// indicator, a conjunct's linker and consonant, a Hangul jamo.
var pairTails = []string{
	"", "a", "\n", "\x1b[0m", "́", "️", "‍", "‍\U0001F642",
	"\U0001F1E7", "\U0001F1EC\U0001F1E7", "्क", "क", "ः",
	"ᅡ", "ᆨ", "\U0001F3FB", "\xff",
}

// pairStrings is every pairRunes rune followed by every ASCII byte, every
// pairRunes rune and the end of the string, followed by every pairTails tail.
func pairStrings() []string {
	var nexts []string
	for b := range 0x80 {
		nexts = append(nexts, string(rune(b)))
	}
	for _, r := range pairRunes {
		nexts = append(nexts, string(r))
	}
	var out []string
	for _, r := range pairRunes {
		out = append(out, string(r))
		for _, next := range nexts {
			for _, tail := range pairTails {
				out = append(out, string(r)+next+tail)
			}
		}
	}
	return out
}

// TestAPairDecidesTheFirstBoundary is the case for pairCells' key. It asks the
// segmenter alone, with no memo, about every string in the grid, and requires
// every string under one key to get the same answer: whether the first rune
// stands by itself, and if so its width. A key that two strings split on would
// let pairCells answer one string with what it learned from the other.
func TestAPairDecidesTheFirstBoundary(t *testing.T) {
	type answer struct {
		alone bool
		width int
	}
	seen := map[uint64]answer{}
	from := map[uint64]string{}
	for _, s := range pairStrings() {
		r, size := utf8.DecodeRuneInString(s)
		key, ok := pairKey(r, s[size:])
		if !ok {
			continue
		}
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		got := answer{alone: len(cluster) == size, width: w}
		if !got.alone {
			got.width = 0
		}
		if prev, ok := seen[key]; ok && prev != got {
			t.Fatalf("%q and %q share a key, but the segmenter answers %+v and %+v", from[key], s, prev, got)
		}
		seen[key], from[key] = got, s
	}
	alone := 0
	for _, a := range seen {
		if a.alone {
			alone++
		}
	}
	if alone == 0 || alone == len(seen) {
		t.Fatalf("%d of %d keys stand alone; the grid should meet both answers", alone, len(seen))
	}
	t.Logf("%d keys, %d of them a rune standing alone", len(seen), alone)
}

// TestFirstClusterAnswersAsTheSegmenter checks pairCells' bookkeeping: over
// the grid, in order and then shuffled so each pair is learned from one string
// and answered for others, firstCluster gives the segmenter's size and width.
func TestFirstClusterAnswersAsTheSegmenter(t *testing.T) {
	grid := pairStrings()
	check := func() {
		t.Helper()
		for _, s := range grid {
			cluster, want := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
			if w, size := firstCluster(s); w != want || size != len(cluster) {
				t.Fatalf("firstCluster(%q) = %d cells, %d bytes; the segmenter says %d cells, %d bytes",
					s, w, size, want, len(cluster))
			}
		}
	}
	check()
	rand.New(rand.NewSource(5)).Shuffle(len(grid), func(i, j int) { grid[i], grid[j] = grid[j], grid[i] })
	check()
}

// TestAPrependRuneJoinsTheTextAfterIt pins the case a one-rune memo got wrong:
// U+0600 stands alone before a control byte but joins a printable one, so what
// it measured before "\n" is not its answer before "a".
func TestAPrependRuneJoinsTheTextAfterIt(t *testing.T) {
	for _, s := range []string{"؀\n", "؀a", "؀ab", "x؀\x1b[0m", "x؀a"} {
		if got, want := Width(s), ansi.StringWidth(s); got != want {
			t.Errorf("Width(%q) = %d, ansi.StringWidth = %d", s, got, want)
		}
	}
}

// FuzzWidth holds Width to ansi.StringWidth on any input, starting from the
// shapes pairCells keys on.
func FuzzWidth(f *testing.F) {
	for _, s := range []string{
		"", "a", "──────", "██▌░░", "│  ├─ ◐ agent", "日本語", "؀a", "؀\n",
		"🇬🇧🇺🇸", "👩‍👩‍👧‍👦", "क्ष", "각", "é́", "\x1b[31m─\x1b[0m",
		"─‍🙂", "\xff─", "─\xff", "�─",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := Width(s), ansi.StringWidth(s); got != want {
			t.Fatalf("Width(%q) = %d, ansi.StringWidth = %d", s, got, want)
		}
	})
}
