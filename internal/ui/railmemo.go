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
// still move -- the rail's geometry, the mode, the cursor -- and due bounds
// what moves on its own: the build notes when the first clock-driven text it
// drew would read differently, and the memo answers until that moment.
type railMemo struct {
	ok    bool
	key   railMemoKey
	lines []contentLine
	// top is the anchor entryLines left behind, which a hit sets again.
	top listAnchor
	// due is when the build's clock-driven text first goes stale; zero if
	// none of it will.
	due time.Time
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
	// next is the session the rail marks as triage's next handover.
	next string
}

// railEntryLines is entryLines over the whole rail, answered from the memo
// while it holds.
func (m *Model) railEntryLines(width, height int) []contentLine {
	key := railMemoKey{width: width, height: height, cursor: m.cursor, mode: m.mode,
		count: len(m.rows), top: m.listTop, theme: current.Name, next: m.triageNext.session}
	if len(m.rows) > 0 {
		key.rows = &m.rows[0]
	}
	memo := &m.railMemo
	now := m.now()
	if memo.ok && memo.key == key && memo.seen < m.updates && (memo.due.IsZero() || now.Before(memo.due)) {
		memo.seen = m.updates
		m.listTop = memo.top
		m.noteFrameDue(memo.due)
		return memo.lines
	}
	m.railClock = railClock{on: true, now: now}
	lines := m.entryLines(m.rows, 0, width, height)
	// Which references a badge counted is not worth tracking: every
	// retirement on the tracker's clock bounds the memo.
	if m.work != nil {
		m.noteTurn(m.work.NextRetirement())
	}
	due := m.railClock.due
	m.railClock = railClock{}
	// A scrolling activity line moves on its own clock, so a rail that may
	// be drawing one is never kept.
	scrolling := m.textScroll == textScrollOn || m.textScroll == textScrollHover && m.activityHover != ""
	*memo = railMemo{ok: !scrolling, key: key, lines: lines,
		top: m.listTop, due: due, seen: m.updates}
	m.noteFrameDue(due)
	m.armRailDue(due)
	return lines
}

// noteFrameDue hands the rail's deadline to the frame being painted, so the
// frame is not reused past it. Outside a paint there is no such frame.
func (m *Model) noteFrameDue(due time.Time) {
	if m.painting {
		m.frameDue = due
	}
}

// railClock is the reading a rail build draws its clock-driven text against,
// so the deadline it notes is measured from the same instant the text was.
type railClock struct {
	on       bool
	now, due time.Time
}

// drawNow is the instant clock-driven text is drawn against: the rail
// build's reading during one, the wall clock elsewhere.
func (m *Model) drawNow() time.Time {
	if m.railClock.on {
		return m.railClock.now
	}
	return time.Now()
}

// noteTurn records that text the rail build is drawing reads differently
// from at on. A zero at never turns. One at or before the build's reading
// leaves the memo nothing to answer, rather than a deadline it would arm a
// timer for and miss.
func (m *Model) noteTurn(at time.Time) {
	c := &m.railClock
	if !c.on || at.IsZero() {
		return
	}
	if !at.After(c.now) {
		at = c.now
	}
	if c.due.IsZero() || at.Before(c.due) {
		c.due = at
	}
}

// railDueMsg is the deadline a rail build armed coming due.
type railDueMsg struct{ at time.Time }

// railDueTimer is the deadline the rail's timer is armed for.
type railDueTimer struct {
	at    time.Time
	timer *time.Timer
}

// armRailDue makes sure a paint happens when the rail's text next turns. The
// board otherwise paints only on a message, and an idle one may have none
// coming, which would leave an age reading "5s ago" for a minute.
func (m *Model) armRailDue(due time.Time) {
	if due.Equal(m.railTimer.at) {
		return
	}
	if m.railTimer.timer != nil {
		m.railTimer.timer.Stop()
	}
	m.railTimer = railDueTimer{at: due}
	if m.post == nil || !due.After(m.now()) {
		return
	}
	post := m.post
	m.railTimer.timer = time.AfterFunc(due.Sub(m.now()), func() { post(railDueMsg{at: due}) })
}

// railDueCame repaints the rail its timer was armed for, once that deadline has
// passed on the clock the memo reads.
func (m *Model) railDueCame(msg railDueMsg) {
	if !msg.at.Equal(m.railTimer.at) {
		m.frameUnchanged()
		return
	}
	m.railTimer = railDueTimer{}
	if msg.at.After(m.now()) {
		// The wall clock was set back while the timer ran.
		m.armRailDue(msg.at)
		m.frameUnchanged()
		return
	}
	m.keepRail()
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
