package status

import (
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// composerReach is how many rows above the caret the prompt marker may sit:
// past the tallest composer any of these tools draws, short of the content
// above it, where a quoted marker in the transcript would otherwise pass for
// the prompt.
const composerReach = 12

// OperatorQuiet is how long the operator's last keystroke into a pane has
// to be behind before the manager types into it. A draft check reads the
// screen, and the screen is where the person was a moment ago: a key that
// lands between that read and the paste is submitted with the sender's
// text. The keystroke itself is known sooner than its echo -- from the
// manager's own forwarding when the pane is in the focus view, from tmux's
// session activity when a terminal is attached to it -- and this is the
// window either has to be clear of. One value, read by the poller that
// keeps the hold and by the reason a sender is given for it.
const OperatorQuiet = 3 * time.Second

// DraftInComposer reports whether anything is written in the tool's
// composer: after the prompt on its marker row, and on every row from there
// down to the caret. The caret row counts only what sits before the caret,
// since a tool draws its placeholder hint after it. The rows between count
// whole, because a composer only grows below its marker when a line was
// written there -- which is the case the caret row alone cannot see, a
// draft that wrapped or took a newline and left the caret on a row with no
// marker at its start. A boxed composer draws its bar on every row instead,
// so the composer is the whole run of marker rows the caret sits in, each
// read past its own bar.
func (e *Engine) DraftInComposer(tool, clean string, caretX, caretY int) bool {
	runes, _ := e.DraftSize(tool, clean, caretX, caretY)
	return runes > 0
}

// DraftAllowance is how much text left at a prompt a caller is willing to give
// up with the process: at most Runes characters and Words words. The zero
// value allows nothing, which is what a caller that must not lose a keystroke
// -- anything delivering a message -- passes.
type DraftAllowance struct{ Runes, Words int }

// Allows reports whether a draft of this size is inside the allowance. An
// empty composer is not a draft, so it always is.
func (a DraftAllowance) Allows(runes, words int) bool {
	return runes == 0 || runes <= a.Runes && words <= a.Words
}

// DraftSize reports how much text the tool's composer holds, in runes and in
// words, over the same rows DraftInComposer reads. Whitespace separates words
// and is not counted itself, so a draft is measured by what somebody actually
// wrote: a stray word costs less to retype than an agent costs to keep
// resident, while a real draft is not the board's to discard.
func (e *Engine) DraftSize(tool, clean string, caretX, caretY int) (runes, words int) {
	rows := strings.Split(clean, "\n")
	top, ok := e.composerTop(tool, rows, caretY)
	if !ok {
		return 0, 0
	}
	for y := top; y <= caretY; y++ {
		from := 0
		if prefix, ok := e.InputPrefix(tool, rows[y]); ok {
			from = ansi.StringWidth(prefix)
		}
		to := -1
		if y == caretY {
			to = caretX
		}
		line := []rune(rows[y])
		inWord := false
		for cell := from; to < 0 || cell < to; {
			index := runeAtColumn(line, cell)
			if index >= len(line) {
				break
			}
			r := line[index]
			if !unicode.IsSpace(r) {
				runes++
				if !inWord {
					words++
					inWord = true
				}
			}
			cell += ansi.StringWidth(string(r))
		}
	}
	return runes, words
}

// composerTop finds the composer the caret sits in, as the row its marker
// starts on, and reports false when the caret is in none.
func (e *Engine) composerTop(tool string, rows []string, caretY int) (int, bool) {
	if caretY < 0 || caretY >= len(rows) {
		return 0, false
	}
	// The composer is the rows the caret sits in: every marker row of a
	// box, or the one plain marker row and the written rows under it. A
	// blank row above the caret is outside it -- a composer only leaves one
	// blank where a newline was just taken, and that is the caret's own row.
	// Without that stop, a line terminal, whose prompt scrolls up as output
	// arrives and whose caret rests on an empty row far below, would read
	// its own history as a draft.
	top := -1
	for y := caretY; y >= 0 && y >= caretY-composerReach; y-- {
		if _, ok := e.InputPrefix(tool, rows[y]); ok {
			top = y
			continue
		}
		if y == caretY {
			continue
		}
		if top >= 0 || strings.TrimSpace(rows[y]) == "" {
			break
		}
	}
	if top < 0 {
		return 0, false
	}
	// A caret resting on a blank row is a newline just taken, and a plain
	// composer draws that row directly under its marker. With written rows
	// between, the shape is a terminal that has printed under its prompt
	// and rests below the output; the one draft it also fits, a wrapped
	// line with a newline after it, is given up to keep history out.
	if strings.TrimSpace(rows[caretY]) == "" && top != caretY-1 {
		return 0, false
	}
	return top, true
}

// ComposerEmpty reports whether the caret sits in the tool's composer with
// nothing written in it. DraftText cannot say so by coming back empty: it
// reads nothing from a screen with no composer near the caret either, which
// is what a capture shows when it lands while the tool is redrawing.
func (e *Engine) ComposerEmpty(tool, clean string, caretX, caretY int) bool {
	if _, ok := e.composerTop(tool, strings.Split(clean, "\n"), caretY); !ok {
		return false
	}
	return !e.DraftInComposer(tool, clean, caretX, caretY)
}

// DraftText is the draft DraftInComposer sees, read back off the screen so
// it can be cleared and typed in again: each composer row past its marker,
// down to the caret's, one line each. The screen cannot tell a line the
// tool wrapped from one the person broke, so a wrapped draft comes back
// broken at the wrap; its words survive. Text after the caret is kept,
// since a tool draws its placeholder only into an empty composer.
func (e *Engine) DraftText(tool, clean string, caretX, caretY int) string {
	if !e.DraftInComposer(tool, clean, caretX, caretY) {
		return ""
	}
	rows := strings.Split(clean, "\n")
	// DraftInComposer has just found this marker.
	top, _ := e.composerTop(tool, rows, caretY)
	// Each row is read as the column its text starts at and the text, so
	// a marker row and the continuation rows drawn under it line up; the
	// indent the composer itself adds is the one every row shares.
	type line struct {
		column int
		text   string
	}
	lines := make([]line, 0, caretY-top+1)
	base := -1
	for y := top; y <= caretY; y++ {
		row, column := rows[y], 0
		if prefix, ok := e.InputPrefix(tool, row); ok {
			row = strings.TrimPrefix(row, prefix)
			column = ansi.StringWidth(prefix)
			// A boxed composer closes each row with the bar it opened.
			if strings.Contains(prefix, "│") {
				row = strings.TrimSuffix(strings.TrimRightFunc(row, unicode.IsSpace), "│")
			}
		}
		text := strings.TrimRightFunc(row, unicode.IsSpace)
		trimmed := strings.TrimLeft(text, " \u00a0")
		column += ansi.StringWidth(text) - ansi.StringWidth(trimmed)
		lines = append(lines, line{column, trimmed})
		if trimmed != "" && (base < 0 || column < base) {
			base = column
		}
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if l.text != "" {
			out[i] = strings.Repeat(" ", l.column-base) + l.text
		}
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// TextBetweenCells reports whether anything but blanks sits in the row
// between two display columns, to the end of the row when to is negative.
// Columns are what tmux reports a caret in, so the walk is in cells.
func TextBetweenCells(row string, from, to int) bool {
	line := []rune(row)
	for cell := from; to < 0 || cell < to; {
		index := runeAtColumn(line, cell)
		if index >= len(line) {
			return false
		}
		if !unicode.IsSpace(line[index]) {
			return true
		}
		cell += ansi.StringWidth(string(line[index]))
	}
	return false
}

// FaintAfterCell reports whether the styled row has text from a display
// column on and all of it is drawn faint. Claude draws its suggested next
// prompt that way into an empty composer, and the stripped capture every
// other check reads cannot tell that hint from a typed line: the styling is
// the only thing that does.
func FaintAfterCell(row string, from int) bool {
	faint, seen := false, false
	cell := 0
	var state byte
	for len(row) > 0 {
		seq, width, n, next := ansi.DecodeSequence(row, state, nil)
		row, state = row[n:], next
		if width == 0 {
			if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
				faint = faintAfterSGR(faint, seq[2:len(seq)-1])
			}
			continue
		}
		if cell >= from && strings.TrimSpace(seq) != "" {
			if !faint {
				return false
			}
			seen = true
		}
		cell += width
	}
	return seen
}

// faintAfterSGR applies one SGR's parameters to the faint attribute: 2 sets
// it, 22 and a reset clear it. A colour's own arguments are skipped, since
// the 2 in 38;2;r;g;b introduces a truecolour and is not faint.
func faintAfterSGR(faint bool, params string) bool {
	fields := strings.Split(params, ";")
	for i := 0; i < len(fields); i++ {
		switch fields[i] {
		case "", "0", "22":
			faint = false
		case "2":
			faint = true
		case "38", "48", "58":
			if i+1 < len(fields) && fields[i+1] == "5" {
				i += 2
			} else if i+1 < len(fields) && fields[i+1] == "2" {
				i += 4
			}
		}
	}
	return faint
}

// runeAtColumn finds which rune sits at a display column, since tmux
// reports the caret in cells and a wide rune covers two.
func runeAtColumn(line []rune, column int) int {
	cell := 0
	for i, r := range line {
		next := cell + ansi.StringWidth(string(r))
		if column < next {
			return i
		}
		cell = next
	}
	return len(line)
}
