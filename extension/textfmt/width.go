package textfmt

import (
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

// Width is the cells s takes in a terminal: ansi.StringWidth with the ASCII case lifted out of the
// grapheme segmenter. StringWidth runs its transition table over the bytes and
// hands every printable one to a fresh grapheme iterator, which at a hundred
// characters a row and fifty rows a frame was a third of the frame's CPU. A
// painted row is nearly all printable ASCII wrapped in SGR sequences, and none
// of it needs segmenting.
//
// The loop below is ansi.stringWidth's own, with two branches added, both
// taken only from the ground state. The first is the printable ASCII byte: the
// table prints 0x20-0x7E, and such a byte is a grapheme cluster by itself
// unless the next byte can join it. Nothing under 0x80 can — every ASCII byte
// is Control, CR, LF or Other in the cluster-break classes, and none of those
// extend a preceding character — so the cell is one and the segmenter has
// nothing to say about it.
//
// The second is the colour sequence, which the table would walk a byte at a
// time and print none of. A painted row is more sequence than text, so it is
// measured in one hop instead. Every other byte takes the original path, with
// the segmenter's answer remembered for a rune that stands by itself
// (firstCluster).
func Width(s string) int {
	if s == "" {
		return 0
	}
	state := parser.GroundState
	width := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if state == parser.GroundState && c >= 0x20 && c < 0x7f &&
			(i+1 == len(s) || s[i+1] < 0x80) {
			width++
			continue
		}
		if state == parser.GroundState && c == 0x1b {
			if size, ok := csiLength(s[i:]); ok {
				i += size - 1
				continue
			}
		}
		next, action := parser.Table.Transition(state, c)
		if action == parser.PrintAction || next == parser.Utf8State {
			w, size := firstCluster(s[i:])
			width += w
			i += size - 1
			state = parser.GroundState
			continue
		}
		state = next
	}
	return width
}

// pairCells remembers what the segmenter said about a rune and the character
// after it. The rail's tree guides, status glyphs, rules and bars are a couple
// of dozen runes standing next to a space or to each other in every row of
// every frame, and each one was costing a fresh grapheme iterator.
//
// A pair is enough of a key because a segmenter starting a cluster decides its
// first boundary from those two characters alone. The rules that look further
// back -- an emoji ZWJ sequence, an Indic conjunct, the parity of a run of
// regional indicators -- need history before the first rune, and a fresh
// segmenter has none. So a rune the segmenter once found to stand by itself
// before a given successor stands by itself before it anywhere, and what it
// measured is the rune's own width.
//
// The table is direct-mapped: a pair has one slot, a newer pair overwrites an
// older one there, and a slot is one atomic word holding its own key, so any
// goroutine reads and writes it with no lock and no allocation. A captured
// pane can put any script on screen; it can churn the table but not grow it.
var pairCells [1 << pairSlotBits]atomic.Uint64

const pairSlotBits = 12

// An ASCII successor is keyed by its class, since every byte in a class plays
// the same part in a boundary. asciiBreak is a control byte or the end of the
// string, before which every cluster ends. asciiText is a printable byte,
// which only a Prepend character such as U+0600 joins.
const (
	asciiBreak rune = 0
	asciiText  rune = ' '
)

// firstCluster is the width and byte size of ansi.FirstGraphemeCluster(s,
// ansi.GraphemeWidth), answered from pairCells when the cluster is one rune.
func firstCluster(s string) (width, size int) {
	r, size := utf8.DecodeRuneInString(s)
	key, ok := pairKey(r, s[size:])
	if !ok {
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		return w, len(cluster)
	}
	// A slot holds key+1 over an 8-bit width, so an empty slot matches no key.
	slot := &pairCells[(key*0x9e3779b97f4a7c15)>>(64-pairSlotBits)]
	if e := slot.Load(); e>>8 == key+1 {
		return int(e & 0xff), size
	}
	cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
	if len(cluster) == size && 0 <= w && w <= 0xff {
		slot.Store((key+1)<<8 | uint64(w))
	}
	return w, len(cluster)
}

// pairKey packs r and the character after it, which opens rest, into
// pairCells' key. A side that decodes as utf8.RuneError has no key: the
// segmenter reads an invalid byte by its own rules, so it is left to the
// segmenter, and U+FFFD, which decodes the same, goes with it.
func pairKey(r rune, rest string) (uint64, bool) {
	if r == utf8.RuneError {
		return 0, false
	}
	var next rune
	switch {
	case rest == "" || rest[0] < 0x20 || rest[0] == 0x7f:
		next = asciiBreak
	case rest[0] < 0x80:
		next = asciiText
	default:
		next, _ = utf8.DecodeRuneInString(rest)
		if next == utf8.RuneError {
			return 0, false
		}
	}
	return uint64(r)<<21 | uint64(next), true
}

// csiLength measures a complete CSI sequence starting at s, which the parser
// table would walk a byte at a time and print none of. A painted row is a
// colour sequence around every few characters, so those bytes outnumber the
// text; here they are one scan and no state.
//
// The shape is the one the table encodes: ESC '[', then parameter bytes
// (0x30-0x3F), then intermediates (0x20-0x2F), then a final byte (0x40-0x7E)
// that dispatches and returns to ground. Anything else -- a truncated
// sequence, a byte out of order -- is handed back to the table unchanged.
func csiLength(s string) (size int, ok bool) {
	if len(s) < 3 || s[1] != '[' {
		return 0, false
	}
	i := 2
	for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
		i++
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i == len(s) || s[i] < 0x40 || s[i] > 0x7e {
		return 0, false
	}
	return i + 1, true
}

// TruncateWidth cuts s to length cells, tail included: ansi.Truncate with the measurement its callers have already
// paid taken off. ansi.Truncate opens by running StringWidth over the whole
// string to learn whether it has anything to do, which was half its time and
// which a caller painting a row has usually just done via Width.
//
// A row that is printable ASCII wrapped in SGR is then also cut here rather
// than by the segmenter: for that alphabet a printable byte is one cell, and
// every byte of a CSI sequence is copied through whatever the cut is doing,
// because none of them prints. A row carrying anything else -- a wide rune, a
// combining mark, an escape that is not a CSI, a control byte -- is handed
// back to ansi.Truncate whole, so the general answer is still the general
// one. Rail rows mostly take that path, because a tree guide is not ASCII;
// what they keep is the measurement.
func TruncateWidth(s string, length int, tail string) string {
	if Width(s) <= length {
		return s
	}
	if !asciiRow(s) {
		return ansi.Truncate(s, length, tail)
	}
	length -= Width(tail)
	if length < 0 {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	width := 0
	ignoring := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			// asciiRow has already read every sequence in s, so this one is
			// complete and the length is there to be had.
			size, _ := csiLength(s[i:])
			out.WriteString(s[i : i+size])
			i += size
			continue
		}
		if !ignoring && width >= length {
			ignoring = true
			out.WriteString(tail)
		}
		if ignoring {
			i++
			continue
		}
		width++
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// asciiRow reports whether s is printable ASCII and complete CSI sequences and
// nothing else, which is the alphabet TruncateWidth can cut on its own. It is
// asked before anything is built so a row that has to go back to ansi.Truncate
// does not pay for a buffer first.
func asciiRow(s string) bool {
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			size, ok := csiLength(s[i:])
			if !ok {
				return false
			}
			i += size
			continue
		}
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
		i++
	}
	return true
}
