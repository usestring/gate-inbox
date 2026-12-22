package ui

import (
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

type recordedMove struct{ id, from, to string }

type recordingObserver struct {
	mu         sync.Mutex
	moves      []recordedMove
	passes     [][]store.Session
	inputs     []extension.OperatorInput
	views      []extension.ViewEvent
	paneInputs []extension.PaneInput
}

func (r *recordingObserver) Transition(id, from, to string, _ time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves = append(r.moves, recordedMove{id, from, to})
}

func (r *recordingObserver) Pass(_ time.Time, sessions []store.Session, _ map[string]priority.Tier, _ map[string]store.Sizing, _ func(string) (extension.SessionUsage, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passes = append(r.passes, sessions)
}

func (r *recordingObserver) View(event extension.ViewEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.views = append(r.views, event)
}

func (r *recordingObserver) Operator(input extension.OperatorInput) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
}

func (r *recordingObserver) PaneInput(input extension.PaneInput) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paneInputs = append(r.paneInputs, input)
}

// A pass reports each status change it stores, once, and every pass it
// finishes, including the ones that moved nothing.
func TestPollPassReportsStoredTransitionsToTheObserver(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	m.form.name.SetValue("observed")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = toolIndexOf(t, m, "claude-hooked")
	pickGroup(t, m, "")
	_, cmd := m.submitForm()
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)
	sess := m.sessionRows()[0]
	if err := m.store.UpdateStatus(sess.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	observer := &recordingObserver{}
	m.ObserveBoard(observer)

	for _, hook := range []string{status.Finished, status.Finished, status.Waiting} {
		writeHookStatus(t, m, sess.ID, hook)
		if msg, failed := m.poller.refreshOnce().(errMsg); failed {
			t.Fatalf("pass: %v", msg.err)
		}
	}

	want := []recordedMove{
		{sess.ID, status.Working, status.Finished},
		{sess.ID, status.Finished, status.Waiting},
	}
	if len(observer.moves) != len(want) {
		t.Fatalf("moves = %v, want %v", observer.moves, want)
	}
	for i := range want {
		if observer.moves[i] != want[i] {
			t.Fatalf("moves = %v, want %v", observer.moves, want)
		}
	}
	if len(observer.passes) != 3 {
		t.Fatalf("passes reported = %d, want 3", len(observer.passes))
	}
	last := observer.passes[2]
	if len(last) != 1 || last[0].ID != sess.ID || last[0].Status != status.Waiting {
		t.Fatalf("last pass = %+v, want the session waiting", last)
	}
}

type fixedPins map[string]string

func (p fixedPins) PinnedStatus(id string) (string, bool) {
	state, ok := p[id]
	return state, ok
}

// A pinned status outranks what the session's hooks report, is stored as a
// transition like any other, and lets go when the pin does.
func TestPollPassShowsAPinnedStatusOverTheHooks(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	m.form.name.SetValue("supervised")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = toolIndexOf(t, m, "claude-hooked")
	pickGroup(t, m, "")
	_, cmd := m.submitForm()
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)
	sess := m.sessionRows()[0]
	if err := m.store.UpdateStatus(sess.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	observer := &recordingObserver{}
	m.ObserveBoard(observer)
	pins := fixedPins{sess.ID: status.Waiting}
	if refresh := m.PinStatuses(pins); refresh == nil {
		t.Fatal("PinStatuses returned no refresh")
	}

	writeHookStatus(t, m, sess.ID, status.Finished)
	if msg, failed := m.poller.refreshOnce().(errMsg); failed {
		t.Fatalf("pass: %v", msg.err)
	}
	delete(pins, sess.ID)
	if msg, failed := m.poller.refreshOnce().(errMsg); failed {
		t.Fatalf("pass: %v", msg.err)
	}

	want := []recordedMove{
		{sess.ID, status.Working, status.Waiting},
		{sess.ID, status.Waiting, status.Finished},
	}
	if len(observer.moves) != len(want) {
		t.Fatalf("moves = %v, want %v", observer.moves, want)
	}
	for i := range want {
		if observer.moves[i] != want[i] {
			t.Fatalf("moves = %v, want %v", observer.moves, want)
		}
	}
}
