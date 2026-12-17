package presence

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

type fakeWriter struct {
	log     []string
	persist map[string]bool
	// down makes every dialog write fail, as a database held busy would.
	down bool
	// presenceDown makes every stretch save fail.
	presenceDown bool
}

var errDown = fmt.Errorf("database is locked")

func (f *fakeWriter) OpenDialogs() (map[string]bool, error) {
	open := map[string]bool{}
	for id, seen := range f.persist {
		open[id] = seen
	}
	return open, nil
}

func (f *fakeWriter) SavePresence(started, ended time.Time, source string) error {
	if f.presenceDown {
		return errDown
	}
	f.log = append(f.log, fmt.Sprintf("presence %d-%d %s", started.Unix(), ended.Unix(), source))
	return nil
}

func (f *fakeWriter) DialogUp(id string, at time.Time) error {
	if f.down {
		return errDown
	}
	f.log = append(f.log, fmt.Sprintf("up %s %d", id, at.Unix()))
	return nil
}

func (f *fakeWriter) DialogViewed(id string, at time.Time) error {
	if f.down {
		return errDown
	}
	f.log = append(f.log, fmt.Sprintf("viewed %s %d", id, at.Unix()))
	return nil
}

func (f *fakeWriter) DialogCleared(id string, at time.Time) error {
	if f.down {
		return errDown
	}
	f.log = append(f.log, fmt.Sprintf("cleared %s %d", id, at.Unix()))
	return nil
}

// drain applies what the observer methods queued, as run would.
func drain(r *Recorder, open map[string]bool) {
	for {
		select {
		case e := <-r.events:
			r.apply(e, open)
		default:
			return
		}
	}
}

// A dialog is written up, first looked at once, and cleared; looks at a
// session with no dialog up, and later looks, write nothing.
func TestDialogEventsWriteOnlyFirstLooks(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(1)})
	r.Transition("a", status.Working, status.Waiting, at(2))
	r.Transition("b", status.Working, status.Waiting, at(3))
	r.View(extension.ViewEvent{Visible: false, SessionID: "b", At: at(4)})
	r.View(extension.ViewEvent{Visible: true, SessionID: "b", At: at(5)})
	r.View(extension.ViewEvent{Visible: true, SessionID: "b", At: at(6)})
	r.Transition("b", status.Waiting, status.Working, at(7))
	r.Transition("a", status.Waiting, status.Waiting, at(8))
	drain(r, open)

	want := []string{"up a 2", "viewed a 2", "up b 3", "viewed b 5", "cleared b 7"}
	if !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// The list's own report names no session, so the board coming back on screen
// over the list counts the session its preview was last reported showing as
// looked at.
func TestListVisibilityRestoresTheSelectedSession(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewList, At: at(1)})
	r.Previewing("a", at(2))
	r.View(extension.ViewEvent{Kind: extension.ViewCursor, Visible: true, Place: extension.ViewList, SessionID: "a", Rows: 1, At: at(2)})
	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: false, Place: extension.ViewList, At: at(3)})
	r.Transition("a", status.Working, status.Waiting, at(4))
	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewList, At: at(5)})
	drain(r, open)

	if want := []string{"up a 4", "viewed a 5"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// A selection the board moves by itself, with no cursor key, is the preview
// the list shows: its dialog counts as looked at, and the session it left
// does not.
func TestPreviewingFollowsSelectionTheBoardMoves(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Previewing("a", at(1))
	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewList, At: at(1)})
	r.Transition("b", status.Working, status.Waiting, at(2))
	r.Previewing("b", at(3))
	r.Transition("a", status.Working, status.Waiting, at(4))
	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewFocus, SessionID: "b", At: at(5)})
	r.Previewing("a", at(6))
	drain(r, open)

	if want := []string{"up b 2", "viewed b 3", "up a 4"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// With no preview drawn beside the list, a cursor resting on a session is not
// a look at it, whatever the list's events name; the preview coming back is.
func TestListWithoutAPreviewShowsNothing(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Previewing("", at(1))
	r.View(extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewList, At: at(1)})
	r.Transition("a", status.Working, status.Waiting, at(2))
	r.View(extension.ViewEvent{Kind: extension.ViewCursor, Visible: true, Place: extension.ViewList, SessionID: "a", Rows: 1, At: at(3)})
	r.View(extension.ViewEvent{Kind: extension.ViewAction, Visible: true, Place: extension.ViewList, SessionID: "a", Action: "rename", At: at(4)})
	r.Transition("b", status.Working, status.Waiting, at(5))
	r.Previewing("b", at(6))
	r.Previewing("", at(7))
	r.Transition("b", status.Waiting, status.Working, at(8))
	r.Transition("b", status.Working, status.Waiting, at(9))
	drain(r, open)

	if want := []string{"up a 2", "up b 5", "viewed b 6", "cleared b 8", "up b 9"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// A key typed into a search or a field reaches only BoardInput, and still
// marks the operator present.
func TestBoardInputMarksPresence(t *testing.T) {
	w := &fakeWriter{}
	now := time.Unix(2000, 0)
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return now }, time.Hour)
	r.BoardInput(now.Add(-5 * time.Second))
	r.sample(nil)
	if want := []string{"presence 1995-1995 board"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// A dialog already up when the board started is restored by the first poll
// pass without a write, so its first look is written.
func TestFirstPassRestoresDialogsAlreadyUp(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Pass(at(1), []store.Session{{ID: "a", Status: status.Waiting}, {ID: "b", Status: status.Working}}, nil, nil, nil)
	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(3)})
	r.View(extension.ViewEvent{Visible: true, SessionID: "b", At: at(4)})
	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(6)})
	drain(r, open)

	want := []string{"viewed a 3"}
	if !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// A status written outside the poller makes no transition, so later passes
// open the dialog a pinned wait put up and close the one a kill took down;
// a dialog the transitions already track is left alone.
func TestLaterPassesReconcileStatusWrittenElsewhere(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Pass(at(1), []store.Session{{ID: "a", Status: status.Working}, {ID: "b", Status: status.Working}}, nil, nil, nil)
	r.Transition("b", status.Working, status.Waiting, at(2))
	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(3)})
	// a pinned to waiting; b's dialog came up through a transition.
	r.Pass(at(4), []store.Session{{ID: "a", Status: status.Waiting}, {ID: "b", Status: status.Waiting}}, nil, nil, nil)
	// a killed: dead with no transition, and b archived.
	r.Pass(at(5), []store.Session{{ID: "a", Status: status.Dead}, {ID: "b", Status: status.Waiting, Archived: true}}, nil, nil, nil)
	drain(r, open)

	want := []string{"up b 2", "up a 4", "viewed a 4"}
	if got := w.log[:min(len(w.log), 3)]; !slices.Equal(got, want) {
		t.Fatalf("writes %q, want %q first", w.log, want)
	}
	cleared := slices.Clone(w.log[3:])
	slices.Sort(cleared)
	if want := []string{"cleared a 5", "cleared b 5"}; !slices.Equal(cleared, want) {
		t.Fatalf("writes %q, want %q last", w.log, want)
	}
}

// A look that comes after a pass is queued but before the writer reaches it
// is written at its own time, not the pass's.
func TestLookAfterAQueuedPassKeepsItsOwnTime(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Pass(at(1), nil, nil, nil, nil)
	r.Pass(at(4), []store.Session{{ID: "a", Status: status.Waiting}}, nil, nil, nil)
	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(6)})
	drain(r, open)

	if want := []string{"up a 4", "viewed a 6"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// Dialog writes the database refuses are held, not tracked as saved, and the
// next pass after it recovers writes them in order at the times they happened.
func TestFailedDialogWritesAreRetried(t *testing.T) {
	w := &fakeWriter{down: true}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Pass(at(1), nil, nil, nil, nil)
	r.Transition("a", status.Working, status.Waiting, at(2))
	r.View(extension.ViewEvent{Visible: true, SessionID: "a", At: at(3)})
	r.Transition("b", status.Working, status.Waiting, at(4))
	// Still down: the pass retries and holds them again.
	r.Pass(at(5), []store.Session{{ID: "a", Status: status.Waiting}, {ID: "b", Status: status.Waiting}}, nil, nil, nil)
	drain(r, open)
	if len(w.log) != 0 || len(open) != 0 {
		t.Fatalf("down database wrote %q, tracked %v", w.log, open)
	}

	w.down = false
	r.Transition("b", status.Waiting, status.Working, at(6))
	r.Pass(at(7), []store.Session{{ID: "a", Status: status.Waiting}, {ID: "b", Status: status.Working}}, nil, nil, nil)
	drain(r, open)

	want := []string{"up b 4", "cleared b 6", "up a 2", "viewed a 3"}
	if !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
	if !maps.Equal(open, map[string]bool{"a": true}) || len(r.unsaved) != 0 {
		t.Fatalf("tracked %v, held %v", open, r.unsaved)
	}
}

// A clear the database refuses keeps the dialog open, so the next pass
// closes it.
func TestFailedClearIsRetried(t *testing.T) {
	w := &fakeWriter{}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return at(0) }, time.Hour)
	open := map[string]bool{}

	r.Pass(at(1), nil, nil, nil, nil)
	r.Transition("a", status.Working, status.Waiting, at(2))
	drain(r, open)
	w.down = true
	r.Transition("a", status.Waiting, status.Working, at(3))
	drain(r, open)
	w.down = false
	r.Pass(at(4), []store.Session{{ID: "a", Status: status.Working}}, nil, nil, nil)
	drain(r, open)

	if want := []string{"up a 2", "cleared a 3"}; !slices.Equal(w.log, want) || len(open) != 0 {
		t.Fatalf("writes %q (want %q), tracked %v", w.log, want, open)
	}
}

// A stretch opens on activity, extends while input keeps coming, and a gap
// longer than awayAfter starts a new one; idle with nothing new writes
// nothing.
func TestSampleOpensExtendsAndSplitsStretches(t *testing.T) {
	w := &fakeWriter{}
	now := time.Unix(1000, 0)
	idle := time.Duration(0)
	r := newRecorder(w, func() (time.Duration, bool) { return idle, true }, func() time.Time { return now }, time.Hour)

	var cur *stretch
	step := func(advance, idleFor time.Duration) {
		now = now.Add(advance)
		idle = idleFor
		cur = r.sample(cur)
	}
	step(0, 0)                           // active at 1000
	step(30*time.Second, 0)              // 1030
	step(30*time.Second, 30*time.Second) // nothing new since 1030
	step(5*time.Minute, 5*time.Minute)   // away: closes
	step(30*time.Second, 0)              // back at 1390: a new stretch

	want := []string{"presence 1000-1000 machine", "presence 1000-1030 machine", "presence 1390-1390 machine"}
	if !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// A stretch save the database refuses is retried on the next sample with no
// new input, and a stretch closed while still unsaved is kept and saved once
// the database recovers.
func TestFailedStretchSavesAreRetried(t *testing.T) {
	w := &fakeWriter{presenceDown: true}
	now := time.Unix(3000, 0)
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return now }, time.Hour)

	r.touch(now)
	cur := r.sample(nil)
	w.presenceDown = false
	now = now.Add(30 * time.Second)
	cur = r.sample(cur)
	if want := []string{"presence 3000-3000 board"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}

	w.presenceDown = true
	r.touch(now)
	cur = r.sample(cur)
	now = now.Add(5 * time.Minute)
	if cur = r.sample(cur); cur != nil {
		t.Fatalf("away operator kept stretch %+v open", cur)
	}
	w.presenceDown = false
	r.sample(cur)
	if want := []string{"presence 3000-3000 board", "presence 3000-3030 board"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// Without a machine-wide reading, board input alone marks presence, and a
// board nobody has touched records none.
func TestSampleFallsBackToBoardInput(t *testing.T) {
	w := &fakeWriter{}
	now := time.Unix(2000, 0)
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, func() time.Time { return now }, time.Hour)
	if cur := r.sample(nil); cur != nil || len(w.log) != 0 {
		t.Fatalf("untouched board recorded %q", w.log)
	}
	r.touch(now.Add(-10 * time.Second))
	r.sample(nil)
	if want := []string{"presence 1990-1990 board"}; !slices.Equal(w.log, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

func TestParseIdle(t *testing.T) {
	d, ok := parseIdle([]byte(`  |   "HIDIdleTime" = 31065208` + "\n"))
	if !ok || d != 31065208*time.Nanosecond {
		t.Fatalf("parseIdle = %v %v", d, ok)
	}
	if _, ok := parseIdle([]byte("nothing")); ok {
		t.Fatal("parsed an idle time from nothing")
	}
}

// Dialogs an earlier board left open are loaded at start: the first pass
// closes one whose session died or was archived while no board ran, and one
// still waiting keeps whether it was seen.
func TestStartClosesDialogsLeftOpenByAnEarlierBoard(t *testing.T) {
	w := &fakeWriter{persist: map[string]bool{"a": false, "b": false, "c": true}}
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, time.Now, time.Hour)
	go r.run()
	r.Pass(time.Unix(5, 0), []store.Session{
		{ID: "a", Status: status.Dead},
		{ID: "b", Status: status.Waiting, Archived: true},
		{ID: "c", Status: status.Waiting},
	}, nil, nil, nil)
	r.View(extension.ViewEvent{Visible: true, SessionID: "c", At: time.Unix(6, 0)})
	r.Stop()
	got := slices.Clone(w.log)
	slices.Sort(got)
	if want := []string{"cleared a 5", "cleared b 5"}; !slices.Equal(got, want) {
		t.Fatalf("writes %q, want %q", w.log, want)
	}
}

// Stop writes what is queued before it returns.
func TestStopDrainsTheQueue(t *testing.T) {
	w := &fakeWriter{}
	r := newRecorder(w, func() (time.Duration, bool) { return 0, false }, time.Now, time.Hour)
	go r.run()
	r.Transition("a", status.Working, status.Waiting, time.Unix(5, 0))
	r.Stop()
	if len(w.log) != 1 || w.log[0] != "up a 5" {
		t.Fatalf("writes %q after Stop", w.log)
	}
}
