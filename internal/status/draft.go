package status

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// composerReach is how many rows above the caret the prompt marker may sit
// in a composer with no rules around it: past the tallest such composer,
// short of the content above it, where a quoted marker in the transcript
// would otherwise pass for the prompt. It is also how far under its marker
// row a draft may run and still be typed back off the screen, since clear
// keys are sized for a draft that tall (see DraftRetypable).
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
//
// A composer framed by rules (see framedComposer) is read to its closing
// rule once the caret is under its marker row. The line breaks before the
// caret say something is written, and a tool draws its placeholder only
// into an empty composer, so the rows under the caret are the draft's too.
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
	c, ok := e.findComposer(tool, rows, caretY)
	if !ok {
		return 0, 0
	}
	last, cut := caretY, true
	if c.framed && caretY > c.top {
		last, cut = c.bottom, false
	}
	for y := c.top; y <= last; y++ {
		from := 0
		if prefix, ok := e.composerMarker(tool, c, y, rows[y]); ok {
			from = ansi.StringWidth(prefix)
		}
		to := -1
		if cut && y == caretY {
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

// composer is where the composer the caret sits in is on screen: top is
// its marker row and bottom the last row there is to read of it. Only a
// framed composer shows where it ends; any other is read down to the
// caret's row.
type composer struct {
	top, bottom int
	framed      bool
}

// findComposer finds the composer the caret sits in, and reports false
// when the caret is in none.
func (e *Engine) findComposer(tool string, rows []string, caretY int) (composer, bool) {
	if c, ok := e.framedComposer(tool, rows, caretY); ok {
		return c, true
	}
	top, ok := e.composerTop(tool, rows, caretY)
	return composer{top: top, bottom: caretY}, ok
}

// framedComposer finds a composer drawn between two rules, as Claude Code
// draws its own: a rule, the marker row right under it, a row for each
// further line of the draft, indented or blank, and a rule closing it.
// Every row between the rules belongs to the composer, however many there
// are, which the caret scan in composerTop cannot see: it stops at the
// first blank row and composerReach rows up.
//
// A rule is a chrome_line row written from its first cell, which no
// composer row is: the marker row starts with the marker, a further row
// with the indent the tool draws it at, and a blank row has nothing
// written. A dialog that draws rules indents its own marker, so it is not
// taken for a composer.
func (e *Engine) framedComposer(tool string, rows []string, caretY int) (composer, bool) {
	tr, known := e.tools[tool]
	if !known || tr.chromeLine == nil || caretY < 0 || caretY >= len(rows) {
		return composer{}, false
	}
	rule := func(y int) bool {
		row := strings.TrimRightFunc(rows[y], unicode.IsSpace)
		return writtenFromFirstCell(row) && tr.chromeLine.MatchString(row)
	}
	// The caret's own row reading as a rule is no frame: a box drawn from
	// the first cell has a bar on every row that its chrome_line can match,
	// and it is read as a box.
	if rule(caretY) {
		return composer{}, false
	}
	above := caretY - 1
	for above >= 0 && !rule(above) {
		above--
	}
	below := caretY + 1
	for below < len(rows) && !rule(below) {
		below++
	}
	if above < 0 || below >= len(rows) {
		return composer{}, false
	}
	top := above + 1
	if prefix, ok := e.InputPrefix(tool, rows[top]); !ok || !writtenFromFirstCell(prefix) {
		return composer{}, false
	}
	for y := top + 1; y < below; y++ {
		if writtenFromFirstCell(rows[y]) {
			return composer{}, false
		}
	}
	return composer{top: top, bottom: below - 1, framed: true}, true
}

// writtenFromFirstCell reports whether something other than a blank sits
// in a row's first cell.
func writtenFromFirstCell(row string) bool {
	r, size := utf8.DecodeRuneInString(row)
	return size > 0 && !unicode.IsSpace(r)
}

// composerMarker returns the marker drawn at the start of row y of c: on
// its marker row, and on every row of a boxed composer, which draws its bar
// down each one. Under a framed composer's marker row, a row is the
// draft's whole, even a line the person began with the marker's glyph.
func (e *Engine) composerMarker(tool string, c composer, y int, row string) (string, bool) {
	if c.framed && y != c.top {
		return "", false
	}
	return e.InputPrefix(tool, row)
}

// composerTop finds the composer the caret sits in by scanning up from the
// caret, for a tool that draws no rules around it: the row its marker
// starts on, and false when the caret is in none.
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
// is what a capture shows when it lands while the tool is redrawing, nor
// from a draft whose caret is parked at its very start, where what follows
// could be a placeholder. A framed composer drawn on more rows than its
// marker row is never empty: it holds a line break, or text under a caret
// parked like that.
func (e *Engine) ComposerEmpty(tool, clean string, caretX, caretY int) bool {
	c, ok := e.findComposer(tool, strings.Split(clean, "\n"), caretY)
	if !ok || (c.framed && c.bottom > c.top) {
		return false
	}
	return !e.DraftInComposer(tool, clean, caretX, caretY)
}

// DraftRetypable reports whether the draft DraftText reads can be cleared
// with the tool's clear keys and typed back in its place. Those keys work
// back from the end of the caret's line, as far as composerReach rows under
// the marker row (Claude Code's are ctrl+e, then a ctrl+u for each row and
// line break), and what goes back in is what the screen shows. So a framed
// composer's draft qualifies only with nothing written under the caret's
// row, no more rows than those keys reach, and fewer than composerWindow,
// past which part of it may be out of sight. A draft that does not qualify
// can still go into the tool's stash, which takes all of it; otherwise it
// waits. The caret scan reads no further than the caret and no taller than
// the keys reach, so a composer with no rules around it always qualifies.
func (e *Engine) DraftRetypable(tool, clean string, caretY int) bool {
	rows := strings.Split(clean, "\n")
	c, ok := e.findComposer(tool, rows, caretY)
	if !ok || !c.framed {
		return true
	}
	if c.bottom-c.top > composerReach || c.bottom-c.top+1 >= composerWindow(paneHeight(rows)) {
		return false
	}
	for y := caretY + 1; y <= c.bottom; y++ {
		if strings.TrimSpace(rows[y]) != "" {
			return false
		}
	}
	return true
}

// composerWindow is how many rows of a draft a framed composer shows at
// most in a pane paneRows tall. Claude Code 2.1.322 shows half the pane
// less five, and three at the least. A taller draft scrolls within those
// rows to keep the caret in view, with the marker on the top row shown
// whatever line of the draft is there, and nothing on screen says the rest
// is out of sight.
func composerWindow(paneRows int) int {
	return max(3, paneRows/2-5)
}

// paneHeight is how many rows a capture holds; the line break after the
// last row starts no row of its own.
func paneHeight(rows []string) int {
	if n := len(rows); n > 0 && rows[n-1] == "" {
		return n - 1
	}
	return len(rows)
}

// DraftText is the draft DraftInComposer sees, read back off the screen so
// it can be cleared and typed in again: each composer row past its marker,
// down to the caret's, or to a framed composer's last row, one line each.
// The screen cannot tell a line the tool wrapped from one the person broke,
// so a wrapped draft comes back broken at the wrap; its words survive. Text
// after the caret is kept, since a tool draws its placeholder only into an
// empty composer. A framed composer shows a tall draft only in part (see
// composerWindow), and DraftText reads the part it shows.
func (e *Engine) DraftText(tool, clean string, caretX, caretY int) string {
	if !e.DraftInComposer(tool, clean, caretX, caretY) {
		return ""
	}
	rows := strings.Split(clean, "\n")
	// DraftInComposer has just found this composer.
	c, _ := e.findComposer(tool, rows, caretY)
	// Each row is read as the column its text starts at and the text, so
	// a marker row and the continuation rows drawn under it line up; the
	// indent the composer itself adds is the one every row shares.
	type line struct {
		column int
		text   string
	}
	lines := make([]line, 0, c.bottom-c.top+1)
	base := -1
	for y := c.top; y <= c.bottom; y++ {
		row, column := rows[y], 0
		if prefix, ok := e.composerMarker(tool, c, y, row); ok {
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
