package ui

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/worklink"
)

// Work references in a captured pane, drawn as links.
//
// An agent writes "owner/repo#12", "repo#12" or a ticket key in a question or a summary, and the
// board shows that pane, in the preview and in a focused session alike, from its own capture. So
// the board can make each reference clickable on the way to the screen without the agent having
// to write an address: it wraps the reference's own cells in an OSC 8 hyperlink, which costs no
// width, so nothing on the row moves. worklink decides what a reference means and leaves plain the
// ones it cannot place; this file only finds them across the rows and paints them.

// paneLinkMemo is the last capture window linked, so a pane that has not changed since the
// previous paint costs a comparison rather than a scan.
type paneLinkMemo struct {
	in, out []string
	width   int
	ctx     *worklink.Context
}

// linkedPaneRows is rows with their references linked for the selected session, memoised on
// the rows, the width and the session's link context.
func (m *Model) linkedPaneRows(rows []string, width int) []string {
	if m.work == nil || len(rows) == 0 {
		return rows
	}
	sess, ok := m.selected()
	if !ok {
		return rows
	}
	ctx := m.work.LinkContext(sess.ID)
	memo := &m.paneLinks
	if memo.ctx == ctx && memo.width == width && slices.Equal(memo.in, rows) {
		return memo.out
	}
	var linkCtx worklink.Context
	if ctx != nil {
		linkCtx = *ctx
	}
	out := linkPaneRows(rows, width, linkCtx)
	*memo = paneLinkMemo{in: slices.Clone(rows), out: out, width: width, ctx: ctx}
	return out
}

// paneLinkText is a window's printable text, every row's in one buffer, with for each byte where
// it sits in its raw row and whether the program already drew it inside a link of its own. One
// buffer rather than one per row, because a busy pane misses the memo on every capture and the
// allocations were most of what a pass cost.
type paneLinkText struct {
	plain  []byte
	at     []int
	inLink []bool
}

// linkPaneRows wraps each reference in rows in an OSC 8 link. A row that fills width and runs
// straight into the next is read as one line with it, so a reference the pane wrapped is found
// whole and both halves link to the same place. Text the program already linked is left alone.
func linkPaneRows(rows []string, width int, ctx worklink.Context) []string {
	if !mayHoldReference(rows, ctx) {
		return rows
	}
	total := 0
	for _, row := range rows {
		total += len(row)
	}
	t := paneLinkText{plain: make([]byte, 0, total), at: make([]int, 0, total), inLink: make([]bool, 0, total)}
	// ends[i] is where row i's text ends in t; it starts where row i-1's ends.
	ends := make([]int, len(rows))
	for i, row := range rows {
		t.read(row)
		ends[i] = len(t.plain)
	}
	rowText := func(i int) (lo, hi int) {
		if i > 0 {
			lo = ends[i-1]
		}
		return lo, ends[i]
	}

	shapes := make([]rowShape, len(rows))
	for i := range rows {
		lo, hi := rowText(i)
		shapes[i] = shapeOf(t.plain[lo:hi])
	}
	measureRuns(shapes)

	// joined is the rows as lines, with a row the pane wrapped run into the next. starts[i] is
	// where row i begins in it. A break the program may have made inside a word is a seam.
	joined := make([]byte, 0, total+len(rows))
	starts := make([]int, len(rows))
	var seams []worklink.Seam
	for i := range rows {
		lo, hi := rowText(i)
		if i > 0 {
			prevLo, prevHi := rowText(i - 1)
			upper, lower := t.plain[prevLo:prevHi], t.plain[lo:hi]
			if !runsOn(upper, lower, width) {
				if mayBreakWord(upper, lower, shapes[i-1], shapes[i]) {
					seams = append(seams, worklink.Seam{
						End:   starts[i-1] + shapes[i-1].trail,
						Start: len(joined) + 1 + shapes[i].lead,
					})
				}
				joined = append(joined, '\n')
			}
		}
		starts[i] = len(joined)
		joined = append(joined, t.plain[lo:hi]...)
	}
	refs := worklink.Resolve(string(joined), ctx, seams)
	if len(refs) == 0 {
		return rows
	}

	type cut struct {
		row, start, end int
		url             string
	}
	var cuts []cut
	for _, ref := range refs {
		if ref.Outcome != worklink.Linked {
			continue
		}
		span := ref.Span
		first := len(cuts)
		for i := range rows {
			lo, hi := rowText(i)
			// The part of the span on row i, in t's indexes.
			a := lo + max(span.Start, starts[i]) - starts[i]
			b := lo + min(span.End, starts[i]+hi-lo) - starts[i]
			if a >= b {
				continue
			}
			if slices.Contains(t.inLink[a:b], true) {
				cuts = cuts[:first]
				break
			}
			cuts = append(cuts, cut{row: i, start: t.at[a], end: t.at[b-1] + 1, url: span.URL})
		}
	}
	if len(cuts) == 0 {
		return rows
	}

	// Spans come back in order and never overlap, so each row's cuts are in order too.
	out := slices.Clone(rows)
	for c := 0; c < len(cuts); {
		i := cuts[c].row
		row := rows[i]
		var b strings.Builder
		b.Grow(len(row) + 96)
		prev := 0
		for ; c < len(cuts) && cuts[c].row == i; c++ {
			b.WriteString(row[prev:cuts[c].start])
			b.WriteString(hyperlink(cuts[c].url, row[cuts[c].start:cuts[c].end]))
			prev = cuts[c].end
		}
		b.WriteString(row[prev:])
		out[i] = b.String()
	}
	return out
}

// mayHoldReference is the cheap test that keeps an ordinary pane off the scan: a GitHub
// reference needs a '#', and a ticket needs a known team.
func mayHoldReference(rows []string, ctx worklink.Context) bool {
	for _, row := range rows {
		if strings.IndexByte(row, '#') >= 0 || (len(ctx.Tickets) > 0 && strings.IndexByte(row, '-') >= 0) {
			return true
		}
	}
	return false
}

// runsOn is whether prev, a row the pane filled to its last cell, carries straight on into next
// rather than ending: the pane wrapped a word, not the program a line.
func runsOn(prev, next []byte, width int) bool {
	// Every cell takes at least a byte, so a row shorter in bytes than the width cannot fill it.
	if len(prev) < width || len(next) == 0 || prev[len(prev)-1] == ' ' || next[0] == ' ' {
		return false
	}
	return textfmt.Width(string(prev)) >= width
}

// rowShape is where a row's own text sits once indent, borders and bullets are set aside: lead
// and trail are its first and past-last byte in the row's plain text, col the column it starts
// at and end the column it stops at.
//
// edge is the furthest any row reaches in the unbroken run of non-blank rows around it, which is
// the least the program's wrap width can be. runEdge and ragged describe the narrower run of
// rows that also start at its column, a paragraph of one element: how far that run reaches, and
// whether rows inside it stop short, which only a program that wraps by word does.
type rowShape struct {
	lead, trail, col, end int
	edge, runEdge         int
	ragged                bool
}

func (r rowShape) blank() bool { return r.lead >= r.trail }

// shapeOf measures one row. Spaces and anything outside ASCII at either end are frame rather
// than text: a dialog's border, a bullet, a selection marker. A column is a rune, which holds for
// the frames and the references this is for.
func shapeOf(plain []byte) rowShape {
	lead := 0
	for lead < len(plain) && (plain[lead] == ' ' || plain[lead] == '\t' || plain[lead] >= 0x80) {
		lead++
	}
	trail := len(plain)
	for trail > lead && (plain[trail-1] == ' ' || plain[trail-1] == '\t' || plain[trail-1] >= 0x80) {
		trail--
	}
	col := utf8.RuneCount(plain[:lead])
	return rowShape{lead: lead, trail: trail, col: col, end: col + utf8.RuneCount(plain[lead:trail])}
}

// measureRuns sets each row's edge, runEdge and ragged from the rows around it.
func measureRuns(shapes []rowShape) {
	for i := 0; i < len(shapes); {
		if shapes[i].blank() {
			i++
			continue
		}
		j, edge := i, 0
		for j < len(shapes) && !shapes[j].blank() {
			edge = max(edge, shapes[j].end)
			j++
		}
		for k := i; k < j; {
			l, runEdge := k, 0
			for l < j && shapes[l].col == shapes[k].col {
				runEdge = max(runEdge, shapes[l].end)
				l++
			}
			// Two rows short by two columns or more: a character wrapper stops short only where an
			// element ends, or by the one column of a space it dropped at a break.
			short := 0
			for m := k; m < l-1; m++ {
				if shapes[m].end <= runEdge-2 {
					short++
				}
			}
			ragged := short >= 2
			for m := k; m < l; m++ {
				shapes[m].edge, shapes[m].runEdge, shapes[m].ragged = edge, runEdge, ragged
			}
			k = l
		}
		i = j
	}
}

// mayBreakWord is whether the program that drew upper and lower could have broken one word
// between them, so that a reference touching the break may be half of a longer one.
//
// Measured on Claude Code: a question, a message and the echoed prompt wrap by word, and break
// only a word longer than the wrap width -- at that width, or after a '-' or '/' short of it. An
// option's label and description wrap by character at their width, splitting any word, and can
// stop one column short where they drop a space. Either way the upper row reaches the right edge
// within a column, or a word wrapper stopped it after a '-' or '/'. A
// break that passes that test is still certainly between words when its rows are one paragraph
// that wraps by word and the two pieces together would have fitted on one line.
func mayBreakWord(upper, lower []byte, up, low rowShape) bool {
	if up.blank() || low.blank() {
		return false
	}
	tail := 0
	for up.trail-tail > up.lead && isWordPiece(upper[up.trail-tail-1]) {
		tail++
	}
	head := 0
	for low.lead+head < low.trail && isWordPiece(lower[low.lead+head]) {
		head++
	}
	if tail == 0 || head == 0 {
		return false
	}
	last := upper[up.trail-1]
	if up.end < up.edge-1 && last != '-' && last != '/' {
		return false
	}
	fits := tail+head <= up.runEdge-up.col
	return !(low.col == up.col && up.ragged && fits)
}

// isWordPiece is a byte that can sit inside a reference, which is what a broken word matters for.
func isWordPiece(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '_' || c == '-' || c == '.' || c == '/' || c == '#'
}

// read appends one captured row's printable bytes, dropping the escape sequences between them.
// An OSC 8 sequence opening a link marks everything up to the one closing it as the program's
// own link.
func (t *paneLinkText) read(row string) {
	inLink := false
	for i := 0; i < len(row); {
		c := row[i]
		if c != 0x1b {
			if c >= 0x20 || c == '\t' {
				t.plain = append(t.plain, c)
				t.at = append(t.at, i)
				t.inLink = append(t.inLink, inLink)
			}
			i++
			continue
		}
		if i+1 >= len(row) {
			break
		}
		switch row[i+1] {
		case '[':
			j := i + 2
			for j < len(row) && (row[j] < 0x40 || row[j] > 0x7e) {
				j++
			}
			i = j + 1
		case ']', 'P', 'X', '^', '_':
			// OSC, DCS, SOS, PM and APC are strings up to a terminator; nothing in one is on
			// screen, and a link cut into one would end it early.
			j := i + 2
			end := len(row)
			for j < len(row) {
				if row[j] == 0x07 {
					end = j + 1
					break
				}
				if row[j] == 0x1b && j+1 < len(row) && row[j+1] == '\\' {
					end = j + 2
					break
				}
				j++
			}
			body := row[i+2 : min(j, len(row))]
			if row[i+1] == ']' && strings.HasPrefix(body, "8;") {
				_, uri, _ := strings.Cut(body[2:], ";")
				inLink = uri != ""
			}
			i = end
		default:
			// Any intermediate bytes, then the final one: "ESC ( B" is one sequence.
			j := i + 1
			for j < len(row) && row[j] >= 0x20 && row[j] <= 0x2f {
				j++
			}
			i = j + 1
		}
	}
}
