package ui

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/worklink"
)

// fuzzLinkContext builds a link context from a few bits, with names the fuzzer's alphabet can
// spell, so that generated text lands on references the context speaks for.
func fuzzLinkContext(seed uint64) worklink.Context {
	owners := []string{"example-org", "fork-org", "ab"}
	ctx := worklink.Context{}
	if seed&1 != 0 {
		ctx.Repo = "example-org/widgets"
	}
	seed >>= 1
	for _, name := range []string{"widgets", "ab", "b"} {
		if seed&1 != 0 {
			if ctx.Names == nil {
				ctx.Names = map[string]string{}
			}
			ctx.Names[name] = owners[(seed>>1)%3] + "/" + name
		}
		seed >>= 3
		if seed&1 != 0 {
			if ctx.Known == nil {
				ctx.Known = map[string][]string{}
			}
			ctx.Known[name] = []string{owners[(seed>>1)%3] + "/" + name}
			if seed&8 != 0 {
				ctx.Known[name] = append(ctx.Known[name], owners[(seed>>4)%3]+"/"+name)
			}
		}
		seed >>= 5
	}
	if seed&1 != 0 {
		ctx.Tickets = map[string]string{"AB": "https://tracker.example/issue/"}
	}
	return ctx
}

// paneAlphabet is what fuzzed pane text is made of: the bytes of references, the punctuation
// around them, and spaces to break on.
const paneAlphabet = "ab-/#123 .,(AB\n" + "widgets " + "example-org/"

// fuzzPaneLines maps arbitrary bytes onto paneAlphabet, one line per '\n'.
func fuzzPaneLines(raw []byte) []string {
	b := make([]byte, len(raw))
	for i, c := range raw {
		b[i] = paneAlphabet[int(c)%len(paneAlphabet)]
	}
	return strings.Split(string(b), "\n")
}

// linkTargets is, for each printable byte of rows in order, the address it is linked to. rows
// hold no escape sequences but the links linkPaneRows draws.
func linkTargets(rows []string) (plain []byte, urls []string) {
	for _, row := range rows {
		url := ""
		for i := 0; i < len(row); {
			if strings.HasPrefix(row[i:], "\x1b]8;;") {
				end := strings.Index(row[i:], "\x1b\\")
				url = row[i+5 : i+end]
				i += end + 2
				continue
			}
			plain = append(plain, row[i])
			urls = append(urls, url)
			i++
		}
	}
	return plain, urls
}

// wrapSeeds are texts with references a wrap can cut, owners included.
var wrapSeeds = []string{
	"merge example-org/widgets#43 and widgets#7 before #12 lands",
	"ab/widgets#1 fork-org/widgets#2 widgets#3",
	"example-org/ab#51 ab#4 b#3 AB-12, (#5)",
	"ab-b/b#12 b#1\nwidgets#3 ab#2",
	"example-org/widgets#43 then widgets#3",
	"ab/b#12 b#3 ab/ab#4 ab#5",
}

// FuzzLinkPaneRowsWrapLinksSubset checks that a pane wrapped at any width links nothing the same
// text unwrapped does not, and links every byte it does link to the same address.
//
// The wrap is by character, as a pane wraps at its own width or a program wraps an option at
// a width narrower than the pane's, and may trim the spaces a row ends in. Lines are kept apart
// by a blank row in both renderings, so the only difference between them is the wrap. The
// alphabet is ASCII, one cell a byte, which is what lets the test cut rows by bytes.
func FuzzLinkPaneRowsWrapLinksSubset(f *testing.F) {
	for _, s := range wrapSeeds {
		f.Add([]byte(s), uint8(9), uint64(0xffffffff), false)
		f.Add([]byte(s), uint8(14), uint64(0x5555555), true)
	}
	f.Fuzz(func(t *testing.T, raw []byte, w uint8, seed uint64, trim bool) {
		if len(raw) > 400 {
			raw = raw[:400]
		}
		width := 4 + int(w)%40
		pane := width
		if w >= 128 {
			pane = 200
		}
		checkWrapSubset(t, fuzzPaneLines(raw), width, pane, fuzzLinkContext(seed), trim)
	})
}

// The fuzzer is unlikely to land a cut exactly where an owner and its name part, so the seeds
// are also tried at every width against the contexts that disagree about them.
func TestLinkPaneRowsWrapLinksSubsetAtEveryWidth(t *testing.T) {
	contexts := []worklink.Context{
		{},
		{Repo: "example-org/widgets", Names: map[string]string{"widgets": "fork-org/widgets", "ab": "ab/ab", "b": "fork-org/b"}},
		{Names: map[string]string{"widgets": "example-org/widgets", "b": "ab/b"}},
		{Known: map[string][]string{"widgets": {"fork-org/widgets"}, "ab": {"example-org/ab", "ab/ab"}, "b": {"ab-b/b"}}},
		{Known: map[string][]string{"widgets": {"example-org/widgets"}, "b": {"fork-org/b"}},
			Tickets: map[string]string{"AB": "https://tracker.example/issue/"}},
	}
	for _, text := range wrapSeeds {
		lines := strings.Split(text, "\n")
		for _, ctx := range contexts {
			for width := 4; width <= 48; width++ {
				for _, pane := range []int{width, 200} {
					checkWrapSubset(t, lines, width, pane, ctx, false)
					checkWrapSubset(t, lines, width, pane, ctx, true)
				}
			}
		}
	}
}

// checkWrapSubset wraps lines by character at width, draws them in a pane pane columns wide,
// and fails t if the wrapped rows link a byte the unwrapped lines do not link to the same
// address. lines are ASCII without escapes.
func checkWrapSubset(t *testing.T, lines []string, width, pane int, ctx worklink.Context, trim bool) {
	t.Helper()
	var whole, wrapped []string
	// at[k] is where wrapped row k's bytes start in whole's printable text.
	var at []int
	offset := 0
	for n, line := range lines {
		if n > 0 {
			whole = append(whole, "")
			wrapped = append(wrapped, "")
			at = append(at, offset)
		}
		whole = append(whole, line)
		for lo := 0; lo < len(line) || lo == 0; lo += width {
			row := line[lo:min(lo+width, len(line))]
			if trim {
				row = strings.TrimRight(row, " ")
			}
			wrapped = append(wrapped, row)
			at = append(at, offset+lo)
			if len(line) == 0 {
				break
			}
		}
		offset += len(line)
	}

	_, wholeURLs := linkTargets(linkPaneRows(whole, 4096, ctx))
	for k, row := range linkPaneRows(wrapped, pane, ctx) {
		_, urls := linkTargets([]string{row})
		for j, url := range urls {
			if url == "" {
				continue
			}
			if want := wholeURLs[at[k]+j]; want != url {
				t.Fatalf("width %d in %d: row %d %q links byte %d to %q; unwrapped it links to %q\nwhole %q\nwrapped %q",
					width, pane, k, wrapped[k], j, url, want, whole, wrapped)
			}
		}
	}
}

// stripOSC8 removes every OSC 8 sequence from s, terminated by ST or BEL, or running to the end.
func stripOSC8(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "\x1b]8;")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i+4:]
		st, bel := strings.Index(s, "\x1b\\"), strings.IndexByte(s, '\a')
		switch {
		case st < 0 && bel < 0:
			return b.String()
		case st >= 0 && (bel < 0 || st < bel):
			s = s[st+2:]
		default:
			s = s[bel+1:]
		}
	}
}

// FuzzLinkPaneRowsOnlyAddsLinks checks that linking a pane adds OSC 8 links and nothing else:
// stripped of them, every row is its input's bytes, and it takes the same cells.
//
// Narrowed for rows that carry OSC 8 of their own: then it is the input stripped the same way
// that comes back, since the stripped output cannot tell a program's link from the board's. And
// width is compared only for rows a tmux capture can hold: valid UTF-8 with no C1 control, whose
// escapes are CSI and OSC. Past that the measurer is a whole terminal parser -- a raw 0x9d opens
// an 8-bit OSC, a tab inside an escape runs and the escape goes on -- which the board need not be.
func FuzzLinkPaneRowsOnlyAddsLinks(f *testing.F) {
	for _, s := range []string{
		"  Merge example-org/widgets#43 and widgets#74?\n\x1b[1m❯ 1. widgets#43\x1b[0m  merge it",
		"see \x1b[36mexample-org/\x1b[1mwidgets#43\x1b[0m now and AB-3",
		"\x1b]8;;https://example.com\x1b\\widgets#4\x1b]8;;\x1b\\ and #5",
		"· widgets#3 \x1b]8;;x\a#9\x1b]8;;\a\x1b]",
		"example-organization-x\ny/widgets#43, then widgets#7",
	} {
		f.Add(s, uint8(28), uint64(0xffffffff))
	}
	f.Fuzz(func(t *testing.T, text string, w uint8, seed uint64) {
		rows := strings.Split(text, "\n")
		width := 1 + int(w)%120
		out := linkPaneRows(rows, width, fuzzLinkContext(seed))
		if len(out) != len(rows) {
			t.Fatalf("%d rows became %d", len(rows), len(out))
		}
		for i := range rows {
			if !strings.Contains(rows[i], "\x1b]8;") {
				if stripOSC8(out[i]) != rows[i] {
					t.Fatalf("row %d:\n in %q\nout %q", i, rows[i], out[i])
				}
			} else if stripOSC8(out[i]) != stripOSC8(rows[i]) {
				t.Fatalf("row %d with its own links:\n in %q\nout %q", i, rows[i], out[i])
			}
			if capturable(rows[i]) && textfmt.Width(out[i]) != textfmt.Width(rows[i]) {
				t.Fatalf("row %d changed width:\n in %q\nout %q", i, rows[i], out[i])
			}
		}
	})
}

// capturable is whether row could come from a tmux capture: valid UTF-8 without C1 controls,
// with no escape but CSI and OSC.
func capturable(row string) bool {
	if !utf8.ValidString(row) {
		return false
	}
	for i := 0; i < len(row); i++ {
		if row[i] == 0x1b && (i+1 == len(row) || (row[i+1] != '[' && row[i+1] != ']')) {
			return false
		}
	}
	for _, r := range row {
		if r >= 0x80 && r <= 0x9f {
			return false
		}
	}
	return true
}
