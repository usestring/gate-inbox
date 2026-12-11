package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/status"
)

// railMemo is the rail's entry rows from the paint that last built them. A
// focused agent mid-turn lands a capture every 40ms, and each one re-rendered
// every entry on the rail, a sixth of the board's CPU under the perf gate, to
// draw them byte for byte as they were: a capture moves the content pane, not
// the rail beside it.
//
// An entry reads too much of the model to key the memo on it. The memo is
// kept instead only across messages whose handler vouched for the rail, by
// leaving the whole frame alone (frameUnchanged) or by calling keepRail, and
// every other message drops it, so a handler nobody has looked at still
// repaints the rail as it always did. The key covers what such a message can
// still move -- the rail's geometry, the mode, the cursor -- and the window
// bounds what moves on its own: the age column, as frameReuseWindow does for a
// whole frame.
type railMemo struct {
	ok    bool
	key   railMemoKey
	lines []contentLine
	// top is the anchor entryLines left behind, which a hit sets again.
	top listAnchor
	at  time.Time
	// seen is the update count the memo last answered at. It serves the
	// first paint after a message and no other, so a paint with no message
	// before it -- a test that set a field by hand -- renders afresh.
	seen uint64
}

type railMemoKey struct {
	width, height, cursor int
	mode                  mode
	rows                  *treeRow
	count                 int
	top                   listAnchor
	theme                 string
}

// railEntryLines is entryLines over the whole rail, answered from the memo
// while it holds.
func (m *Model) railEntryLines(width, height int) []contentLine {
	key := railMemoKey{width: width, height: height, cursor: m.cursor, mode: m.mode,
		count: len(m.rows), top: m.listTop, theme: current.Name}
	if len(m.rows) > 0 {
		key.rows = &m.rows[0]
	}
	memo := &m.railMemo
	if memo.ok && memo.key == key && memo.seen < m.updates && time.Since(memo.at) < frameReuseWindow {
		memo.seen = m.updates
		m.listTop = memo.top
		return memo.lines
	}
	lines := m.entryLines(m.rows, 0, width, height)
	// A scrolling activity line moves on its own clock, so a rail that may
	// be drawing one is never kept.
	scrolling := m.textScroll == textScrollOn || m.textScroll == textScrollHover && m.activityHover != ""
	*memo = railMemo{ok: !scrolling, key: key, lines: lines,
		top: m.listTop, at: time.Now(), seen: m.updates}
	return lines
}

// keepRail marks a message whose handler changed nothing a rail entry reads,
// so the next paint may answer the rail from its memo.
func (m *Model) keepRail() { m.railKept = true }

// railDrawsLoader reports whether a rail entry turns with the loader's
// phase: a starting session's glyph does, on its own row or on a header
// standing in for it, which hasStartingRow does not count.
func (m *Model) railDrawsLoader() bool {
	for _, row := range m.rows {
		if row.sess.Status == status.Starting {
			return true
		}
	}
	return false
}

// settleRail closes out a message for the rail memo: it counts the message
// and drops the memo unless everything that ran for it vouched for the rail.
func (m *Model) settleRail(vouched bool) {
	m.updates++
	if !vouched {
		m.railMemo = railMemo{}
	}
	m.railKept = false
}
