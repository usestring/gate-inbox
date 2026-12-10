package ui

// paneRowMemo is the pane rows the latest paints drew, by what was captured
// and the width it was drawn at. A busy agent's capture lands every 40ms and
// changes a row or two, scrolling the rest up by one, and every paint drew
// each row again: stripping the sequences that would scroll the board,
// dropping control bytes, measuring and padding, for the same text at the
// same width. previewLine reads nothing but its arguments, so those two are
// a whole key, and keying on the text rather than the row's place keeps a row
// that scrolled up a hit.
//
// It holds the paint in progress and the one before it, so it never holds
// more than two panes' rows. Its keys are the capture's own rows, which keeps
// the previous capture alive for one paint longer than it would be.
type paneRowMemo struct {
	last, this map[paneRowKey]string
}

type paneRowKey struct {
	raw   string
	width int
}

// begin starts a paint: the rows the previous paint drew can still be
// answered, and older ones are dropped.
func (c *paneRowMemo) begin() {
	c.last, c.this = c.this, c.last
	clear(c.this)
}

// line is previewLine(raw, width), answered from this paint or the one
// before it when either drew the same row at the same width.
func (c *paneRowMemo) line(raw string, width int) string {
	key := paneRowKey{raw: raw, width: width}
	if out, ok := c.this[key]; ok {
		return out
	}
	out, ok := c.last[key]
	if !ok {
		out = previewLine(raw, width)
	}
	if c.this == nil {
		c.this = make(map[paneRowKey]string)
	}
	c.this[key] = out
	return out
}
