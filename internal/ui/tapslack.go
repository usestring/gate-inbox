package ui

// The ask card's choices and the reply row are one text row tall, and a
// thumb on a 48x25 phone covers about four. A tap one row off, on the rule
// over the reply row or the blank row under it, did nothing and said
// nothing. So a tap on a row with nothing to hit, beside exactly one row of
// choices or replies, is taken as a tap on that row. A row that is itself a
// target keeps its taps, and a blank row between two targets is left alone
// rather than guessed at. Either way the tap only arms: the second tap is
// on what the card then shows armed.

// slackRow is the body row a tap on row y acts on: y itself, or its one
// neighbour holding choices or replies when y holds nothing.
func (h railHitMap) slackRow(x, y int) int {
	if !h.contains(x, y) || h.targets(y) {
		return y
	}
	above := y-1 >= 0 && h.tapRow(y-1)
	below := y+1 < len(h.links) && h.tapRow(y+1)
	switch {
	case above && !below:
		return y - 1
	case below && !above:
		return y + 1
	}
	return y
}

// tapRow reports whether row y is an ask choice or a reply row.
func (h railHitMap) tapRow(y int) bool {
	return h.choices[y] > 0 || len(h.replies[y]) > 0
}

// targets reports whether row y answers a tap of its own.
func (h railHitMap) targets(y int) bool {
	return h.tapRow(y) || h.sessions[y] != "" || h.links[y] != "" || h.copyIDs[y] != "" ||
		h.folds[y] != "" || h.costs[y] || h.reviews[y] != "" || h.quotas[y] != "" || h.needsYou[y] || h.presses[y] != ""
}
