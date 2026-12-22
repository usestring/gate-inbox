package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/logging"
)

// stepLoopClock makes every read of the guard's clock step forward by step,
// so a handler looks as slow as the test needs without being slow.
func stepLoopClock(t *testing.T, step time.Duration) *time.Time {
	t.Helper()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	loopNow = func() time.Time {
		now = now.Add(step)
		return now
	}
	t.Cleanup(func() { loopNow = time.Now })
	return &now
}

type slowLoopTestMsg struct{}

// A handler that holds the loop is logged by what it handled and where, once
// a minute per cause, and the next line says how many it held back.
func TestASlowHandlerIsLoggedOnceAMinuteByWhatItHandled(t *testing.T) {
	path := logToTempAt(t, logging.LevelWarn)
	now := stepLoopClock(t, 150*time.Millisecond)
	m := dispatchModel()

	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(slowLoopTestMsg{})
	*now = now.Add(loopSlowLogEvery)
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})

	if !strings.Contains(m.dumpState(), "loopHeld=4 worst=150ms") {
		t.Errorf("the dump does not count the four holds:\n%s", m.dumpState())
	}
	lines := strings.Split(strings.TrimSpace(readLog(t, path)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines (down, the message, down again a minute on), got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for i, want := range [][]string{
		{`board event loop held`, `by=update`, `what="key down"`, `took=150ms`, `mode=list`, `branch=list`},
		{`what=ui.slowLoopTestMsg`},
		{`what="key down"`, `alsoSinceLast=1`, `worstSinceLast=150ms`},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d lacks %s:\n%s", i+1, w, lines[i])
			}
		}
	}
	if strings.Contains(lines[0], "alsoSinceLast") {
		t.Errorf("the first line claims holds before it:\n%s", lines[0])
	}
}

// A slow frame is logged by the mode it painted; a fast handler or frame is
// not logged at all.
func TestASlowFrameIsLoggedAndAFastOneIsNot(t *testing.T) {
	path := logToTempAt(t, logging.LevelWarn)
	m := dispatchModel()
	stepLoopClock(t, time.Millisecond)
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.frame()
	stepLoopClock(t, 200*time.Millisecond)
	m.frame()

	body := strings.TrimSpace(readLog(t, path))
	if strings.Count(body, "\n") != 0 {
		t.Fatalf("want only the slow frame's line, got:\n%s", body)
	}
	for _, want := range []string{`by=frame`, `what=list`, `took=200ms`, `rows=3`, `width=120`} {
		if !strings.Contains(body, want) {
			t.Errorf("the frame line lacks %s:\n%s", want, body)
		}
	}
}
