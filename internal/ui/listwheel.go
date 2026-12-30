package ui

import (
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// A swipe scrolls the list in the phone frame. Termius sends a one-finger
// drag as wheel notches once the board asks for mouse reporting, which it
// always does, and the one-panel frame has no preview for a notch to walk,
// so the gesture a thumb makes first did nothing.
//
// The desk swallows a notch over the rail on purpose (#110): there a notch
// that moved the cursor silently retargeted every key that followed, while
// the eye was on the preview. A swipe here moves the window instead, and
// takes the cursor along only as far as the window needs to keep it in
// sight, the way a pager does. The cursor's row is always drawn, boxed, in
// the frame the operator is looking at, so what the next key acts on stays
// on screen.

// listWheelStep is the entries one notch scrolls.
const listWheelStep = 3

// listScrolls reports whether a wheel notch over the rail scrolls it: the
// list screen in the phone frame, where no preview sits beside the rail.
func (m *Model) listScrolls() bool {
	if m.mode != modeList || !m.phoneKeys() || m.onReviewsTab() {
		return false
	}
	_, right := m.splitWidths()
	return right == 0
}

// scrollList moves the rail's window by delta entries and brings the cursor
// inside it if the window left it behind.
func (m *Model) scrollList(delta int) tea.Cmd {
	if len(m.rows) == 0 || delta == 0 {
		return nil
	}
	top := m.listTopIndex()
	next := min(max(top+delta, 0), len(m.rows)-1)
	if next == top {
		return nil
	}
	m.listTop = listAnchor{key: rowKey(m.rows[next]), index: next}
	first, last := m.listWindowAt(next)
	cursor := m.cursor
	switch {
	case cursor < first:
		cursor = m.selectableFrom(first, 1)
	case cursor > last:
		cursor = m.selectableFrom(last, -1)
	}
	if cursor == m.cursor {
		return nil
	}
	return m.settleCursor(cursor)
}

// listTopIndex is the rail's top entry from the last paint.
func (m *Model) listTopIndex() int {
	if m.listTop.key != "" {
		for i := range m.rows {
			if rowKey(m.rows[i]) == m.listTop.key {
				return i
			}
		}
	}
	return min(max(m.listTop.index, 0), max(len(m.rows)-1, 0))
}

// listWindowAt is the range of entries the cursor may sit on for a window
// starting at top to stay there: lineWindow keeps scrollMargin entries
// around the cursor, so the cursor stays that far inside the window's
// edges, except at the ends of the list.
func (m *Model) listWindowAt(top int) (int, int) {
	room := m.railMemo.key.height - 1
	if room <= 0 {
		room = max(1, m.listBodyHeight()-1)
	}
	boxExtra := 0
	if m.cursorBoxed() {
		boxExtra = 2
	}
	used, end := 0, top
	for end < len(m.rows) {
		h := m.entryHeight(m.rows[end])
		if used+h+boxExtra > room {
			break
		}
		used += h
		end++
	}
	first, last := top, end-1
	if top > 0 {
		first = min(top+scrollMargin, len(m.rows)-1)
	}
	if end < len(m.rows) {
		last = max(end-1-scrollMargin, first)
	}
	return first, max(last, first)
}

// selectableFrom is the first row from index, stepping by step, that the
// cursor may stand on: artifact rows are skipped, as stepCursor skips them.
func (m *Model) selectableFrom(index, step int) int {
	for i := index; i >= 0 && i < len(m.rows); i += step {
		if !m.rows[i].isArtifact() {
			return i
		}
	}
	for i := index; i >= 0 && i < len(m.rows); i -= step {
		if !m.rows[i].isArtifact() {
			return i
		}
	}
	return m.cursor
}

// moreRow matches the rail's "↑ 7 more" and "↓ 7 more" counters.
var moreRow = regexp.MustCompile(`^\s*([↑↓]) \d+ more\s*$`)

// tapListMore answers a tap on the rail's "more" counter with a page of
// scroll in its direction, and reports whether the tap landed on one.
func (m *Model) tapListMore(click tea.MouseClickMsg) (tea.Cmd, bool) {
	if m.mode != modeList || click.Button != tea.MouseLeft || click.Mod != 0 || m.lastFrame == "" {
		return nil, false
	}
	lines := strings.Split(m.lastFrame, "\n")
	if click.Y < m.listChromeRows() || click.Y >= len(lines) || click.Y >= m.height-m.footerRows() {
		return nil, false
	}
	left, _ := m.splitWidths()
	if click.X >= left {
		return nil, false
	}
	match := moreRow.FindStringSubmatch(cellSlice(ansi.Strip(lines[click.Y]), 0, left))
	if match == nil {
		return nil, false
	}
	page := max(listWheelStep, (m.listBodyHeight()-2)/max(1, m.entryHeight(treeRow{}))/2)
	if match[1] == "↑" {
		page = -page
	}
	return m.scrollList(page), true
}
