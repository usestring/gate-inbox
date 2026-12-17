package ui

import (
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/snippets"
)

func (r *recordingObserver) viewEvents() []extension.ViewEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]extension.ViewEvent(nil), r.views...)
}

func launchNamed(t *testing.T, m *Model, name string) {
	t.Helper()
	m.openForm()
	m.form.name.SetValue(name)
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = toolIndexOf(t, m, "claude-hooked")
	pickGroup(t, m, "")
	_, cmd := m.submitForm()
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)
}

// Extensions hear where the operator is once, then each key that moves the
// cursor, then going into a focused session and back to the list.
func TestBoardReportsWhereTheOperatorIs(t *testing.T) {
	m := buildModel(t)
	launchNamed(t, m, "first")
	launchNamed(t, m, "second")
	observer := &recordingObserver{}
	m.ObserveBoard(observer)
	m.selectSessionRow(t, "first")
	first := m.cursorSessionID()

	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m.enterFocusOn(t, "first")
	m.Update(nil)
	m.applyCmd(t, m.leaveFocus())
	m.Update(nil)

	got := observer.viewEvents()
	type seen struct {
		kind    extension.ViewKind
		place   extension.ViewPlace
		session string
		rows    int
	}
	var kinds []seen
	for _, e := range got {
		if e.At.IsZero() {
			t.Fatalf("event without a time: %+v", e)
		}
		kinds = append(kinds, seen{e.Kind, e.Place, e.SessionID, e.Rows})
	}
	if len(kinds) != 5 {
		t.Fatalf("events = %+v", kinds)
	}
	if kinds[0].kind != extension.ViewChanged || kinds[0].place != extension.ViewList {
		t.Errorf("first event = %+v, want where the operator starts", kinds[0])
	}
	if kinds[1].kind != extension.ViewCursor || kinds[1].rows <= 0 || kinds[1].session == first {
		t.Errorf("down = %+v", kinds[1])
	}
	if kinds[2].kind != extension.ViewCursor || kinds[2].rows >= 0 || kinds[2].session != first {
		t.Errorf("up = %+v", kinds[2])
	}
	if kinds[3] != (seen{extension.ViewChanged, extension.ViewFocus, first, 0}) {
		t.Errorf("focus = %+v", kinds[3])
	}
	if kinds[4] != (seen{extension.ViewChanged, extension.ViewList, "", 0}) {
		t.Errorf("leave = %+v", kinds[4])
	}
}

// Extensions hear each action the operator asks for, by key, snippet or
// palette, with whether triage or a search was on, and nothing for the keys
// that move the cursor or are typed into the search.
func TestBoardReportsTheActionsTheOperatorRuns(t *testing.T) {
	m := buildModel(t)
	launchNamed(t, m, "first")
	m.snips = snippets.Set{Snippets: snippets.Defaults()}
	observer := &recordingObserver{}
	m.ObserveBoard(observer)
	m.selectSessionRow(t, "first")
	first := m.cursorSessionID()

	m.Update(runeKey("ctrl+f"))
	m.Update(runeKey("x"))
	m.Update(namedKey(tea.KeyEscape))
	m.applyCmd(t, m.clearSearch())
	m.selectSessionRow(t, "first")
	m.openQuickMode()
	m.Update(runeKey("y"))
	m.quick.active = false
	m.triage = true
	m.Update(nil)
	_, cmd := m.runQuickAction(quickActionEntry{action: keymap.Mute})
	m.applyCmd(t, cmd)
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})

	type seen struct {
		action, snippet string
		via             extension.ViewVia
		triage, filter  bool
		session         string
	}
	var actions []seen
	filtered, triaged := false, false
	for _, e := range observer.viewEvents() {
		switch e.Kind {
		case extension.ViewAction:
			actions = append(actions, seen{e.Action, e.Snippet, e.Via, e.Triage, e.Filtered, e.SessionID})
		case extension.ViewChanged:
			filtered = filtered || e.Filtered
			triaged = triaged || e.Triage
		}
	}
	if len(actions) == 3 {
		actions[2].session = "" // triage lists only what waits, so the row may be gone
	}
	want := []seen{
		{"search", "", extension.ViaKey, false, false, first},
		{extension.ActionSnippet, "y", extension.ViaMenu, false, false, first},
		{"mute", "", extension.ViaPalette, true, false, ""},
	}
	if len(actions) != len(want) {
		t.Fatalf("actions = %+v, want %+v", actions, want)
	}
	for i := range want {
		if actions[i] != want[i] {
			t.Errorf("action %d = %+v, want %+v", i, actions[i], want[i])
		}
	}
	if !filtered || !triaged {
		t.Errorf("ViewChanged reported search %v and triage %v, want both", filtered, triaged)
	}
}

// watchingObserver is a recordingObserver that is also a BoardWatcher.
type watchingObserver struct {
	recordingObserver
	previews []string
	inputs   int
}

func (w *watchingObserver) Previewing(id string, _ time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.previews = append(w.previews, id)
}

func (w *watchingObserver) BoardInput(time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inputs++
}

// A watcher hears the session under the list's cursor when a search moves it
// with no cursor key, and every key typed into that search.
func TestBoardWatcherHearsSelectionAndTypedInput(t *testing.T) {
	m := buildModel(t)
	launchNamed(t, m, "alpha")
	launchNamed(t, m, "bravo")
	observer := &watchingObserver{}
	m.ObserveBoard(observer)
	m.selectSessionRow(t, "alpha")
	alpha := m.cursorSessionID()
	m.Update(nil)

	m.Update(runeKey("ctrl+f"))
	for _, r := range "bravo" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(m.sessionRows()) != 1 {
		t.Fatalf("search left %v", sessionNames(m))
	}
	now := m.cursorSessionID()
	if now == alpha {
		t.Fatal("the search did not move the selection off the session it filtered out")
	}

	observer.mu.Lock()
	defer observer.mu.Unlock()
	if len(observer.previews) < 2 || observer.previews[0] != alpha || observer.previews[len(observer.previews)-1] != now {
		t.Errorf("previews = %q, want %q first and %q last", observer.previews, alpha, now)
	}
	if observer.inputs != 6 {
		t.Errorf("inputs = %d, want 6", observer.inputs)
	}
	for _, e := range observer.views {
		if e.Kind == extension.ViewCursor {
			t.Errorf("search reported a cursor move: %+v", e)
		}
	}
}

// A watcher hears a click and a wheel scroll as input, since scrolling a
// conversation reports no view event, and not a pointer passing over.
func TestBoardWatcherHearsMouseGestures(t *testing.T) {
	m := buildModel(t)
	launchNamed(t, m, "alpha")
	observer := &watchingObserver{}
	m.ObserveBoard(observer)
	m.Update(nil)

	m.Update(tea.MouseMotionMsg{X: 1, Y: 1})
	m.Update(tea.MouseWheelMsg{X: 1, Y: 1, Button: tea.MouseWheelDown})
	m.Update(tea.MouseClickMsg{X: 1, Y: 1, Button: tea.MouseLeft})

	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.inputs != 2 {
		t.Errorf("inputs = %d, want 2", observer.inputs)
	}
}

// A watcher hears no preview while the list draws no pane beside it -- in the
// board layout, on a terminal too narrow for two panels, or under a
// full-screen view -- and the selected session again once the pane is back.
func TestBoardWatcherHearsNoPreviewWithoutAPane(t *testing.T) {
	m := buildModel(t)
	launchNamed(t, m, "alpha")
	observer := &watchingObserver{}
	m.ObserveBoard(observer)
	m.selectSessionRow(t, "alpha")
	alpha := m.cursorSessionID()
	if _, right := m.splitWidths(); right == 0 {
		t.Fatalf("width %d leaves the list one panel to start with", m.width)
	}
	m.Update(nil)

	layout, wide := m.layout, m.width
	m.layout = layoutBoard
	m.Update(nil)
	m.layout = layout
	m.Update(nil)
	m.Update(tea.WindowSizeMsg{Width: minSplitWidth - 1, Height: m.height})
	m.Update(tea.WindowSizeMsg{Width: wide, Height: m.height})
	m.mode = modeHelp
	m.Update(nil)
	m.mode = modeList
	m.Update(nil)

	observer.mu.Lock()
	defer observer.mu.Unlock()
	if want := []string{alpha, "", alpha, "", alpha, "", alpha}; !slices.Equal(observer.previews, want) {
		t.Errorf("previews = %q, want %q", observer.previews, want)
	}
}
