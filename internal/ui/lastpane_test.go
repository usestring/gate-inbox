package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
)

// focusRow puts the cursor on a named session and focuses it, the two keys
// an operator presses to arrive in a pane.
func focusRow(t testing.TB, m *Model, name string) {
	t.Helper()
	m.selectSessionRow(t, name)
	_, cmd := m.focusSelected()
	if m.mode != modeFocus {
		t.Fatalf("focusing %q left mode %v, err = %q", name, m.mode, m.errBar.text)
	}
	m.applyCmd(t, cmd)
}

// Pressing l steps back to the session focused before this one, and
// pressing it again keeps walking further back through the ones before
// that. An operator unwinding a run across several panes presses one key
// per step rather than re-finding each row through the groups, the folds
// and whatever the filter is doing.
func TestLastPaneSwapsBetweenTheTwoSessions(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)

	back, cmd := m.focusLastPane()
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, back.(*Model)); got != "alpha" {
		t.Fatalf("l from beta focused %q, want alpha (err %q)", got, m.errBar.text)
	}
	m.leaveFocusForFixture(t)

	if _, cmd := m.focusLastPane(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeFocus {
		t.Error("l again focused a session with nothing further behind it")
	}
}

// Five steps back across six panes: the walk remembers at least five.
func TestLastPaneWalksBackThroughFiveSessions(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	names := []string{"one", "two", "three", "four", "five", "six"}
	for _, name := range names {
		createSession(t, m, name, dir, "")
	}
	for _, name := range names {
		focusRow(t, m, name)
		m.leaveFocusForFixture(t)
	}

	for i := len(names) - 2; i >= 0; i-- {
		back, cmd := m.focusLastPane()
		m.applyCmd(t, cmd)
		if got := lastPaneName(t, back.(*Model)); got != names[i] {
			t.Fatalf("step back focused %q, want %q (err %q)", got, names[i], m.errBar.text)
		}
		m.leaveFocusForFixture(t)
	}
}

// A session that has left the board is skipped on the way back rather than
// landed on: the walk continues to the nearest one still listed.
func TestLastPaneSkipsSessionsThatLeftTheBoard(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")
	createSession(t, m, "gamma", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "gamma")
	m.leaveFocusForFixture(t)

	m.selectSessionRow(t, "beta")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.applyCmd(t, m.confirmAnswer(t))

	back, cmd := m.focusLastPane()
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, back.(*Model)); got != "alpha" {
		t.Fatalf("l from gamma focused %q, want alpha past archived beta (err %q)", got, m.errBar.text)
	}
}

func TestLastPaneSkipsRemovedPane(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	for _, tc := range []string{"row still visible", "row deleted and older pane folded"} {
		t.Run(tc, func(t *testing.T) {
			m := buildModel(t)
			dir := t.TempDir()
			if err := m.store.CreateGroup("backend", dir); err != nil {
				t.Fatal(err)
			}
			loadStoredRows(t, m)
			createSession(t, m, "older", dir, "backend")
			createSession(t, m, "previous", dir, rootGroup)
			createSession(t, m, "current", dir, rootGroup)

			focusRow(t, m, "older")
			m.leaveFocusForFixture(t)
			focusRow(t, m, "previous")
			previous, _ := m.selected()
			m.leaveFocusForFixture(t)
			focusRow(t, m, "current")

			if tc == "row still visible" {
				if err := m.tmux.Kill(previous.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := m.deleteSessions([]store.Session{previous}); err != nil {
					t.Fatal(err)
				}
				m.collapsed["backend"] = true
				m.rebuildRows()
			}

			_, cmd := m.Update(key("ctrl+l"))
			m.applyCmd(t, cmd)
			if got := lastPaneName(t, m); got != "older" {
				t.Fatalf("Back focused %q, want older (err %q)", got, m.errBar.text)
			}
		})
	}
}

// A previous pane the search put on screen from inside a folded group is
// opened back up when the search is dropped, not skipped as gone.
func TestLastPaneOpensTheFoldOverASearchMatch(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "alpha", dir, "backend")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)

	m.collapsed["backend"] = true
	m.search = "alpha"
	m.rebuildRows()

	back, cmd := m.focusLastPane()
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, back.(*Model)); got != "alpha" {
		t.Fatalf("l focused %q, want alpha from the folded group (err %q)", got, m.errBar.text)
	}
	if m.collapsed["backend"] {
		t.Fatal("the group is still folded over the pane l landed on")
	}
}

// Re-entering the session already focused does not add a step to the
// walk. Without this, leaving A and going straight back into it would
// record A behind itself, and the key would stop going anywhere.
func TestRefocusingTheSameSessionKeepsThePair(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)

	back, cmd := m.focusLastPane()
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, back.(*Model)); got != "alpha" {
		t.Errorf("after re-entering beta, l focused %q, want alpha (err %q)", got, m.errBar.text)
	}
}

// A refused focus is not a session the operator was on, so it must not
// enter the walk.
func TestARefusedFocusDoesNotEnterThePair(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)

	// Archived rows refuse focus, and t is what puts one back on the board
	// to aim at.
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.applyCmd(t, m.confirmAnswer(t))
	m.showArchived = true
	loadStoredRows(t, m)
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.focusSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeFocus {
		t.Fatal("an archived row accepted focus; the fixture no longer refuses")
	}
	if m.prevFocusID != m.sessionID(t, "alpha") {
		t.Error("a refused focus rewrote the walk")
	}
}

// The walk is held as session ids, so a rail rebuilt under the operator --
// a poll reordering it, a fold, a filter -- still sends l to the same agent
// rather than to whoever now sits at that row.
func TestLastPaneSurvivesTheRowsBeingRebuilt(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")
	createSession(t, m, "gamma", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "gamma")
	m.leaveFocusForFixture(t)

	m.selectSessionRow(t, "alpha")
	if _, cmd := m.reorderSelected(1); cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.rebuildRows()

	back, cmd := m.focusLastPane()
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, back.(*Model)); got != "alpha" {
		t.Errorf("after a reorder, l focused %q, want alpha (err %q)", got, m.errBar.text)
	}
}

// Nothing to go back to is a refusal, not a jump to whatever row is nearest:
// the next key an operator presses goes into a pane, so landing in the wrong
// one is worse than landing nowhere.
func TestLastPaneRefusesWithNothingBehindIt(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")

	if _, cmd := m.focusLastPane(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeFocus {
		t.Fatal("l focused a session with no previous one")
	}
	if !strings.Contains(m.errBar.text, "before") {
		t.Errorf("bar said %q; it should say there is nothing behind the key", m.errBar.text)
	}
}

// A previous session that has left the board -- archived, or gone -- is
// skipped on the way back, and l says so instead of guessing when nothing
// behind it is left.
func TestLastPaneRefusesWhenThePreviousSessionIsGone(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)

	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.applyCmd(t, m.confirmAnswer(t))

	if _, cmd := m.focusLastPane(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeFocus {
		t.Fatal("l focused an archived session")
	}
	if !strings.Contains(m.errBar.text, "not on the board") {
		t.Errorf("bar said %q; it should say the session has left the board", m.errBar.text)
	}
}

// The default row always names the key so the hotkey is discoverable
// before the first walk exists; the peek names it only once there is
// somewhere to go back to. The default row carries it in the core pairs
// rather than the cut-first tail, and the focused footer names its own
// chord where the keys are actually pressed.
func TestTheFooterNamesLastPaneOnlyOnceItWorks(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	lastPane := m.tightCap(keymap.ContextList, keymap.LastPane)
	if legendHasPair(m.viewLegend(), lastPane) {
		t.Error("the footer named l with nothing behind it")
	}
	if !legendHasPair(m.defaultRowLegend(), lastPane) {
		t.Error("the default row did not name last pane with nothing behind it")
	}
	createSession(t, m, "beta", dir, "")
	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)
	if !legendHasPair(m.viewLegend(), lastPane) {
		t.Error("the footer did not name last pane once history existed")
	}
	if !legendHasPair(m.defaultRowLegend(), lastPane) {
		t.Error("the default row did not name last pane once history existed")
	}
}

// Inside a pane the chord is named on the focused footer, where the keys
// are actually pressed: every plain key there goes to the agent, so an
// unlisted chord is an undiscoverable one.
func TestFocusedFooterNamesLastPane(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")

	focusRow(t, m, "alpha")
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	if !strings.Contains(m.viewFooter(), "last pane") {
		t.Error("the focused footer did not name last pane")
	}
}

func legendHasPair(section legendSection, key string) bool {
	for _, pair := range section.pairs {
		if pair[0] == key {
			return true
		}
	}
	return false
}

// lastPaneName is the name of the session the model is focused on.
func lastPaneName(t testing.TB, m *Model) string {
	t.Helper()
	if m.mode != modeFocus {
		return ""
	}
	sess, ok := m.selected()
	if !ok {
		t.Fatal("focus mode with no selected session")
	}
	return sess.Name
}

// sessionID resolves a fixture session's id from its name.
func (m *Model) sessionID(t testing.TB, name string) string {
	t.Helper()
	for _, sess := range m.sessions {
		if sess.Name == name {
			return sess.ID
		}
	}
	t.Fatalf("no session named %q", name)
	return ""
}

// confirmAnswer says yes to the dialog on screen, ticking its box first when
// it has one.
func (m *Model) confirmAnswer(t testing.TB) tea.Cmd {
	t.Helper()
	if m.mode != modeConfirmDelete {
		t.Fatalf("no confirmation on screen; mode is %v", m.mode)
	}
	if m.confirm.ack != "" {
		m.handleConfirmKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	}
	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	return cmd
}

func TestLastPaneKeepsSearchForHiddenPreviousSession(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, rootGroup)
	createSession(t, m, "beta", dir, rootGroup)
	focusRow(t, m, "alpha")
	alpha := m.focusedID
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	m.leaveFocusForFixture(t)
	m.extHidden = map[string]bool{alpha: true}
	m.search = "alpha"
	m.rebuildRows()
	back, _ := m.focusLastPane()
	if got := lastPaneName(t, back.(*Model)); got != "alpha" || m.search == "" {
		t.Fatalf("focused=%q search=%q, want hidden alpha with search", got, m.search)
	}
}

func TestFailedLastPaneKeepsHiddenFocusedSession(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), rootGroup)
	createSession(t, m, "beta", t.TempDir(), rootGroup)
	focusRow(t, m, "alpha")
	alpha := m.focusedID
	m.focusHistory = []string{"missing"}
	m.extHidden = map[string]bool{alpha: true}
	m.search = "alpha"
	m.rebuildRows()
	m.focusLastPane()
	selected, ok := m.selected()
	if !ok || m.mode != modeFocus || selected.ID != alpha || m.search == "" {
		t.Fatalf("mode=%v selected=%+v search=%q, want original focused session", m.mode, selected, m.search)
	}
}

func TestLastPaneRefusalKeepsCurrentFocus(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, rootGroup)
	createSession(t, m, "beta", dir, rootGroup)
	focusRow(t, m, "alpha")
	alpha := m.focusedID
	m.leaveFocusForFixture(t)
	focusRow(t, m, "beta")
	beta := m.focusedID
	if err := m.tmux.Kill(alpha); err != nil {
		t.Fatal(err)
	}
	m.focusLastPane()
	selected, ok := m.selected()
	if !ok || m.mode != modeFocus || selected.ID != beta {
		t.Fatalf("mode=%v selected=%+v, want the original focused session", m.mode, selected)
	}
}
