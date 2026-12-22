package ui

// paintMemo remembers what paint returned while the last frame and the one
// being built were painted, so a row that comes out the same as last time
// skips the work of painting it again.
//
// paint is most of a frame's cost: it walks each row twice to re-apply the
// fill after every reset and once more to measure it. Every row is painted
// at least twice -- inside its column and, under the default OLED theme, again
// across the whole frame -- and the rail's own rows a third time before
// either. Between two frames almost every row is the same, so almost all of
// that work repeats what the last frame did.
//
// paint is a pure function of its three arguments, which together are the
// key, so an answer from the memo is the answer paint would give. The memo
// holds two frames at most: turn drops what the frame before the last
// painted and nothing else. It is only handed out while a frame is painted
// (see paints), so nothing outside a frame can make it grow.
type paintMemo struct {
	prev, cur map[paintKey]string
}

type paintKey struct {
	s     string
	width int
	bg    string
}

// paint is paint(s, width, bg), from this frame or the last one when either
// painted the same row. A nil memo paints.
func (p *paintMemo) paint(s string, width int, bg string) string {
	if p == nil {
		return paint(s, width, bg)
	}
	key := paintKey{s: s, width: width, bg: bg}
	if out, ok := p.cur[key]; ok {
		return out
	}
	out, ok := p.prev[key]
	if !ok {
		out = paint(s, width, bg)
	}
	if p.cur == nil {
		p.cur = map[paintKey]string{}
	}
	p.cur[key] = out
	return out
}

// turn ends a frame. What it painted is what the next frame may reuse, and
// rows only the frame before it painted are let go. The maps are swapped and
// cleared rather than remade, so a steady frame allocates nothing here.
func (p *paintMemo) turn() {
	p.prev, p.cur = p.cur, p.prev
	clear(p.cur)
}

// paints is the memo while a frame is being painted, and nil otherwise. Only
// a frame turns the memo, so a row painted outside one -- by a handler, or a
// test -- would sit in it until the next frame; handing those callers nil
// keeps the memo at the rows of two frames.
func (m *Model) paints() *paintMemo {
	if !m.painting {
		return nil
	}
	return &m.paintMemo
}
