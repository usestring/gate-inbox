package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/logging"
)

// Update and View share one goroutine, so a handler or a frame that blocks
// freezes the whole board: keys queue, nothing repaints. When a long snippet
// held the loop for a second on 2026-12-09, the log said nothing, because the
// only clocks on this path ran when someone was tracing. These clocks always
// run. A pair of reads costs well under a microsecond, against a 16 ms frame.
//
// A hold over loopSlow is logged as a warning, named by its message type (a
// key press only by its kind of key, as traces name it) and the mode it ran
// in, so the next freeze names its own cause. Each cause logs at most once a
// minute, carrying how many more it had since and the worst of them, so a
// handler slow on every message cannot flood the log. A cause that goes quiet
// after a suppressed hold reports it only through the dump's totals.

const (
	// loopSlow is a hold the operator sees: six frames at sixty a second.
	loopSlow = 100 * time.Millisecond
	// loopSlowLogEvery is how often one cause may log.
	loopSlowLogEvery = time.Minute
)

// loopNow is the clock the guard reads. A var so a test can make every
// message look slow without making one slow.
var loopNow = time.Now

// loopWatch tallies the holds since the board started, for the log and for
// a dump.
type loopWatch struct {
	causes  map[string]*slowCause
	held    int
	worst   time.Duration
	worstBy string
	worstAt time.Time
}

// slowCause is one cause's log line rate limit.
type slowCause struct {
	loggedAt time.Time
	since    int
	worst    time.Duration
}

// note records one hold of took by kind ("update" or "frame") and what, and
// logs it unless the same cause logged within loopSlowLogEvery.
func (w *loopWatch) note(kind, what string, took time.Duration, now time.Time, fields ...any) {
	by := kind + " " + what
	w.held++
	if took > w.worst {
		w.worst, w.worstBy, w.worstAt = took, by, now
	}
	if w.causes == nil {
		w.causes = map[string]*slowCause{}
	}
	cause := w.causes[by]
	if cause == nil {
		cause = &slowCause{}
		w.causes[by] = cause
	}
	if !cause.loggedAt.IsZero() && now.Sub(cause.loggedAt) < loopSlowLogEvery {
		cause.since++
		cause.worst = max(cause.worst, took)
		return
	}
	args := append([]any{"by", kind, "what", what, "took", took.Round(time.Millisecond)}, fields...)
	if cause.since > 0 {
		args = append(args, "alsoSinceLast", cause.since, "worstSinceLast", cause.worst.Round(time.Millisecond))
	}
	logging.Warn("board event loop held", args...)
	*cause = slowCause{loggedAt: now}
}

// noteSlowUpdate records a handler that held the loop for took. branch is the
// handler a key or mouse input was dispatched to, empty for other messages.
func (m *Model) noteSlowUpdate(msg tea.Msg, key tea.KeyPressMsg, isKey bool, branch string, before, after mode, took time.Duration) {
	what := msgName(msg)
	if isKey {
		what = "key " + traceKeyName(key)
	}
	fields := []any{"mode", before.String()}
	if after != before {
		fields = append(fields, "became", after.String())
	}
	if branch != "" {
		fields = append(fields, "branch", branch)
	}
	m.loopHeld.note("update", what, took, loopNow(), fields...)
}

// noteSlowFrame records a full paint that held the loop for took.
func (m *Model) noteSlowFrame(took time.Duration) {
	m.loopHeld.note("frame", m.mode.String(), took, loopNow(),
		"rows", len(m.rows), "sessions", len(m.sessions), "width", m.width, "height", m.height)
}
