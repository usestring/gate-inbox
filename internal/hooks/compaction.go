package hooks

import (
	"bytes"
	"strings"

	"github.com/usestring/gate-inbox/internal/status"
)

// A compaction Claude Code runs between turns.
//
// Claude Code compacts a conversation resting between turns, before its
// prompt cache expires ("Compacted while idle"), about an hour after the turn
// ended. Its hooks log it as any compaction: PreCompact writes working, and
// PostCompact settles the row idle (postCompactCommand). Read as a status,
// that is a turn: the row left the rest the turn ended in, and came back idle
// and unacknowledged. On the live board on 2026-12-27, all fifteen resting
// rows whose log ended on one read idle with acked unset, which no turn end
// produces: an
// unread answer stopped reading finished, and a read one lost its
// acknowledgement, so the operator could no longer tell either from a row
// with nothing to say.
//
// Nothing was said in it, so it changes nothing about the row. A compaction
// in the middle of a turn follows a working line, and the turn goes on.

const (
	preCompactEvent = "PreCompact"
	// PostCompactEvent names the line a compaction logs when it is done.
	PostCompactEvent = "PostCompact"
)

// IsCompaction reports whether ev is a line a compaction's own hooks wrote.
func IsCompaction(ev Event) bool {
	return ev.Name == preCompactEvent || ev.Name == PostCompactEvent
}

// IdleCompaction reports whether events, the newest stretch of a session's
// hook log, end on one or more compactions run between turns, running or
// done, and the rest the session was in before the first: finished, idle or
// errored. A log that begins at the compaction cannot say what came before
// it, and reports false.
func IdleCompaction(events []Event) (rest string, ok bool) {
	i := len(events) - 1
	compacted := false
	for i >= 0 {
		j := i
		if events[j].State == status.Idle && events[j].Name == PostCompactEvent {
			j--
		}
		if j < 0 || events[j].State != status.Working || events[j].Name != preCompactEvent {
			break
		}
		compacted = true
		i = j - 1
	}
	if !compacted || i < 0 {
		return "", false
	}
	switch before := events[i].State; before {
	case status.Finished, status.Idle, status.Errored:
		return before, true
	}
	return "", false
}

// recentEventsBytes is how much of a log RecentEvents reads: a line is a
// status and an event name, so this holds a few dozen.
const recentEventsBytes = 1 << 10

// RecentEvents returns the newest events in a session's hook log, oldest
// first, or nil when there is none. Only the tail is read.
func (m *Manager) RecentEvents(id string) []Event {
	raw, start, ok := readLog(id, m.StatusFile(id), func(size int64) int64 { return size - recentEventsBytes })
	if !ok {
		return nil
	}
	if start > 0 {
		// The first line is cut short; drop it.
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			raw = raw[i+1:]
		}
	}
	var events []Event
	for _, line := range strings.Split(string(raw), "\n") {
		if ev, ok := parseEvent(line); ok {
			events = append(events, ev)
		}
	}
	return events
}
