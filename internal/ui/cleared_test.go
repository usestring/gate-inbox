package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func drainedBoard(t *testing.T) *Model {
	t.Helper()
	m := buildModel(t)
	adoptForeignPane(t, m, "busy", "busy", status.Working)
	loadStoredRows(t, m)
	m.statusesAsOf = m.now()
	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeCleared {
		t.Fatalf("a drained queue left mode %v, want the inbox-cleared pane", m.mode)
	}
	return m
}

func TestInboxZeroWaitsForFinishedAndHibernatingSessions(t *testing.T) {
	m := buildModel(t)
	m.triageOrder = triageOrderQuestionsOnly
	adoptForeignPane(t, m, "done", "done", status.Finished)
	adoptForeignPane(t, m, "asleep", "asleep", status.Working)
	loadStoredRows(t, m)
	sessions := slices.Clone(m.sessions)
	hibernated := []string{"asleep"}
	m.Update(refreshMsg{sessions: sessions, hibernated: hibernated, listedAt: m.now()})

	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeList || m.cursorSessionID() != "done" {
		t.Fatalf("questions-only triage left mode %v on %q, want the list on done", m.mode, m.cursorSessionID())
	}

	working := slices.Clone(sessions)
	for i := range working {
		working[i].Status = status.Working
	}
	m.Update(refreshMsg{sessions: working, hibernated: hibernated, listedAt: m.now()})
	m.applyIfAny(t, m.toggleTriage())
	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeList {
		t.Fatalf("a hibernation marker with an older working status left mode %v, want the list", m.mode)
	}

	m.Update(refreshMsg{sessions: working, listedAt: m.now()})
	m.applyIfAny(t, m.toggleTriage())
	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeCleared {
		t.Fatalf("after the finish and hibernation cleared, mode = %v, want Inbox Zero", m.mode)
	}

	m.Update(refreshMsg{sessions: working, hibernated: hibernated, listedAt: m.now()})
	if m.mode != modeList {
		t.Fatalf("a new hibernation marker left mode %v, want the list", m.mode)
	}
}

func TestInboxZeroRequiresAWorkingOrErroredBoard(t *testing.T) {
	for _, state := range []string{
		status.Working, status.Errored, status.Waiting, status.Finished, status.Idle,
		status.Dead, status.Starting, status.Background, status.Delegating,
		status.Pending, status.Hibernating, "unknown",
	} {
		t.Run(state, func(t *testing.T) {
			m := Model{
				statusesAsOf: time.Now(),
				sessions: []store.Session{
					{Status: status.Working},
					{Status: state},
					{Status: status.Finished, Archived: true},
				},
			}
			if got, want := m.inboxZeroEligible(), state == status.Working || state == status.Errored; got != want {
				t.Fatalf("Inbox Zero eligibility with %s = %t, want %t", state, got, want)
			}
		})
	}
}

func TestInboxZeroWaitsForTheFirstSnapshot(t *testing.T) {
	m := buildModel(t)
	m.Update(key("ctrl+i"))
	if m.mode != modeList {
		t.Fatalf("before the first poll, mode = %v, want the list", m.mode)
	}
	m.Update(refreshMsg{listedAt: m.now()})
	if m.mode != modeCleared {
		t.Fatalf("after the first empty snapshot, mode = %v, want Inbox Zero", m.mode)
	}
}

func TestInboxZeroClosesWhenAFilteredSessionBecomesIdle(t *testing.T) {
	m := drainedBoard(t)
	adoptForeignPane(t, m, "other", "other", status.Working)
	loadStoredRows(t, m)
	m.selectSessionRow(t, "busy")
	m.statusFilter = statusFilterAttention
	sessions := slices.Clone(m.sessions)
	for i := range sessions {
		if sessions[i].ID == "other" {
			sessions[i].Status = status.Idle
		}
	}
	m.Update(refreshMsg{sessions: sessions, listedAt: m.now()})
	if m.mode != modeList || slices.ContainsFunc(m.rows, func(row treeRow) bool { return row.sess.ID == "other" }) {
		t.Fatalf("a hidden idle session left mode %v, want the list with the attention filter applied", m.mode)
	}
}

// A drained queue stays open, and the next session to need a person is what
// reopens it -- a permission prompt in any session included. That is no
// reason to take the pane the operator is reading on the list, which scrolls
// back exactly as a focused one does.
func TestADrainedDrainLeavesAScrolledBackPreviewAlone(t *testing.T) {
	m := drainedBoard(t)
	m.handleClearedKey(key("esc"))
	if m.mode != modeList || !m.triageResume {
		t.Fatalf("leaving Inbox Zero left mode %v, resuming %t, want the list with the drain open", m.mode, m.triageResume)
	}
	adoptForeignPane(t, m, "ask", "ask", status.Waiting)
	loadStoredRows(t, m)
	m.rebuildRows()
	if _, ok := m.selected(); !ok {
		t.Fatal("nothing is selected on the list, so there is no preview to read")
	}
	// The preview draws the conversation instead of the pane whenever there
	// is one, and only the scrollback on screen is being read.
	m.conversation = nil
	if m.showsConversation() {
		t.Fatal("the preview shows the conversation, so the pane's scrollback is not on screen")
	}
	m.pane.history = 200
	m.scrollFocusLines(-focusScrollStep * 2)
	if !m.scrolledBack() {
		t.Fatal("the preview did not scroll back, so there is no reader to leave alone")
	}
	if cmd := m.triagePickupCmd(); cmd != nil {
		t.Fatal("the drain took the screen from an operator reading a scrolled-back preview")
	}

	m.scrollFocusLines(focusScrollStep * 2)
	if m.scrolledBack() {
		t.Fatal("the preview is still scrolled back after returning to its live bottom")
	}
	if cmd := m.triagePickupCmd(); cmd == nil {
		t.Fatal("the drained drain stopped picking up work once the operator was back at the live bottom")
	}
}

func TestInboxZeroSettingTogglesADrainedQueue(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(skipInboxZeroSetting, "on"); err != nil {
		t.Fatal(err)
	}
	m.skipInboxZero = storedSkipInboxZero(m.store)
	adoptForeignPane(t, m, "busy", "busy", status.Working)
	loadStoredRows(t, m)
	m.statusesAsOf = m.now()
	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeList {
		t.Fatalf("a saved Skip Inbox Zero preference left mode %v, want the list", m.mode)
	}

	for _, wantMode := range []mode{modeCleared, modeList} {
		m.Update(key("ctrl+s"))
		m.Update(tea.PasteMsg{Content: "inbox zero"})
		m.Update(key("right"))
		m.Update(key("enter"))
		if skip := storedSkipInboxZero(m.store); skip != (wantMode == modeList) {
			t.Fatalf("Inbox Zero setting did not save for mode %v: %s", wantMode, m.errBar.text)
		}
		m.applyIfAny(t, m.toggleTriage())
		m.applyIfAny(t, m.toggleTriage())
		if m.mode != wantMode {
			t.Fatalf("a drained queue left mode %v, want %v", m.mode, wantMode)
		}
		if m.mode == modeCleared {
			m.Update(key("esc"))
		}
	}
}

// The pane replaces the session preview beside the list rather than taking
// the screen the way the new-session form does.
func TestTheClearedPaneDrawsBesideTheList(t *testing.T) {
	m := drainedBoard(t)
	m.selectSessionRow(t, "busy")
	frame := ansi.Strip(m.frame())
	if strings.Contains(frame, selectionBorder.Left) {
		t.Fatalf("the rail shows a selected row while the prompt has focus:\n%s", frame)
	}
	if strings.Contains(ansi.Strip(m.viewFooter()), "attach") {
		t.Fatal("the footer offers actions on a session while the prompt has focus")
	}
	if !strings.Contains(frame, "inbox zero") || !strings.Contains(frame, `\o/`) {
		t.Fatalf("the frame does not show the congratulations:\n%s", frame)
	}
	if !strings.Contains(frame, "busy") {
		t.Fatalf("the list is not on screen beside the pane:\n%s", frame)
	}
	for _, want := range []string{"launch", "dismiss"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("the pane does not offer %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "children") || strings.Contains(frame, "perms") {
		t.Fatalf("the pane draws the full form's fields:\n%s", frame)
	}
}

func TestInboxZeroUsesBoardShortcuts(t *testing.T) {
	for _, shortcut := range []struct {
		key  string
		mode mode
	}{
		{"ctrl+k", modeQuickActions},
		{"ctrl+s", modeSettings},
		{"ctrl+g", modePanePicker},
		{"f3", modeList},
	} {
		t.Run(shortcut.key, func(t *testing.T) {
			m := drainedBoard(t)
			m.Update(key(shortcut.key))
			if m.mode != shortcut.mode || m.triageResume {
				t.Fatalf("shortcut left mode %v, resuming triage %t, want mode %v", m.mode, m.triageResume, shortcut.mode)
			}
		})
	}
}

func TestSearchFromInboxZero(t *testing.T) {
	m := drainedBoard(t)
	adoptForeignPane(t, m, "other", "other", status.Working)
	loadStoredRows(t, m)

	m.Update(key("ctrl+f"))
	if m.mode != modeList || !m.searching || m.triageResume {
		t.Fatalf("search left mode %v, searching %t, resuming triage %t, want the list with search open", m.mode, m.searching, m.triageResume)
	}

	m.Update(key("b"))
	m.Update(tea.PasteMsg{Content: "usy"})
	m.Update(key("enter"))
	rows := m.sessionRows()
	if m.searching || m.search != "busy" || len(rows) != 1 || rows[0].ID != "busy" {
		t.Fatalf("search left field open %t, query %q, matches %v, want the applied filter on busy", m.searching, m.search, sessionNames(m))
	}
}

func TestBoardShortcutsKeepInboxZeroDraft(t *testing.T) {
	m := drainedBoard(t)
	m.typeInto(t, "k")
	for _, shortcut := range []string{"ctrl+f", "ctrl+k", "ctrl+j", "ctrl+alt+n", "ctrl+down"} {
		m.Update(key(shortcut))
		if got := m.form.prompt.input.Value(); m.mode != modeCleared || m.searching || got != "k" {
			t.Fatalf("%s left mode %v, searching %t and draft %q, want Inbox Zero with the draft", shortcut, m.mode, m.searching, got)
		}
	}
}

func TestInboxZeroSessionClickReturnsToTheList(t *testing.T) {
	for _, setting := range []struct {
		name    string
		reviews bool
	}{{"reviews off", false}, {"reviews on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			m := drainedBoard(t)
			m.reviewQueue = setting.reviews
			adoptForeignPane(t, m, "other", "other", status.Working)
			loadStoredRows(t, m)
			m.selectSessionRow(t, "busy")
			m.View()
			y := slices.Index(m.railHit.sessions, "other")
			if y < 0 {
				t.Fatal("the session is missing from the rail")
			}

			m.Update(tea.MouseClickMsg{X: m.railHit.x, Y: m.listChromeRows() + y, Button: tea.MouseLeft})
			selected, ok := m.selected()
			if m.mode != modeList || !ok || selected.ID != "other" || m.triageResume {
				t.Fatalf("click left mode %v, selected %q, resuming %t, want the list on other", m.mode, selected.ID, m.triageResume)
			}
		})
	}
}

func TestBackFromInboxZeroReturnsToTheLastFocusedPane(t *testing.T) {
	for _, chord := range []string{"ctrl+l", "alt+;"} {
		t.Run(chord, func(t *testing.T) {
			m := buildModel(t)
			adoptForeignPane(t, m, "earlier", "earlier", status.Working)
			adoptForeignPane(t, m, "last", "last", status.Working)
			loadStoredRows(t, m)
			focusRow(t, m, "earlier")
			m.leaveFocusForFixture(t)
			focusRow(t, m, "last")
			m.leaveFocusForFixture(t)
			setStatus(t, m, "earlier", status.Working)
			setStatus(t, m, "last", status.Working)
			loadStoredRows(t, m)
			m.selectSessionRow(t, "last")
			last, _ := m.selected()
			m.mute(last)
			m.statusesAsOf = m.now()
			m.applyIfAny(t, m.toggleTriage())
			if m.mode != modeCleared {
				t.Fatalf("draining left mode %v, want inbox zero", m.mode)
			}

			_, cmd := m.Update(key(chord))
			m.applyCmd(t, cmd)
			if got := lastPaneName(t, m); got != "last" {
				t.Fatalf("back focused %q, want last", got)
			}
			if m.isMuted(last) {
				t.Fatal("back left the reopened session muted")
			}

			_, cmd = m.Update(key(chord))
			m.applyCmd(t, cmd)
			if got := lastPaneName(t, m); got != "earlier" {
				t.Fatalf("second back focused %q, want earlier", got)
			}
		})
	}
}

func TestPrintableBackBindingDoesNotInterruptInboxZeroDraft(t *testing.T) {
	m := drainedBoard(t)
	m.noteFocused("busy")
	keys, problems := keymap.New(keymap.Overrides{
		keymap.ContextList: {keymap.LastPane: {"l"}},
	})
	if len(problems) > 0 {
		t.Fatalf("could not remap list Back: %v", problems)
	}
	m.keys = keys
	m.typeInto(t, "he")

	_, cmd := m.Update(key("l"))
	m.applyCmd(t, cmd)
	if got := m.form.prompt.input.Value(); m.mode != modeCleared || got != "hel" {
		t.Fatalf("typing l left mode %v and draft %q, want Inbox Zero and hel", m.mode, got)
	}

	_, cmd = m.Update(key("alt+;"))
	m.applyCmd(t, cmd)
	if got := lastPaneName(t, m); got != "busy" {
		t.Fatalf("Back chord focused %q, want busy", got)
	}
}

func TestEscDismissesTheClearedPane(t *testing.T) {
	m := drainedBoard(t)
	m.typeInto(t, "draft")
	m.handleClearedKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeList {
		t.Fatalf("esc left mode %v, want the list", m.mode)
	}
	if !m.triage {
		t.Fatal("dismissing the pane left triage")
	}
}

// The list is on screen, so its triage toggle works without a dismiss first.
func TestTheTriageKeyLeavesTriageFromTheClearedPane(t *testing.T) {
	m := drainedBoard(t)
	updated, cmd := m.handleKey(key("ctrl+i"))
	m = updated.(*Model)
	m.applyCmd(t, cmd)
	if m.triage || m.mode != modeList {
		t.Fatalf("the triage key left triage %t mode %v, want the tree", m.triage, m.mode)
	}
}

// An untouched pane is no draft to protect, so work that comes back takes the
// operator straight to it; a typed prompt holds the pane (see
// TestTriagePicksUpFinishedArrivingAfterDrain).
func TestAnUntouchedClearedPaneYieldsToReturningWork(t *testing.T) {
	m := drainedBoard(t)
	if !m.clearedYields() {
		t.Fatal("an empty pane refuses the pickup")
	}
	m.typeInto(t, "x")
	if m.clearedYields() {
		t.Fatal("a typed prompt yields the pane")
	}
}

// Auto leaves the launch to the operator's routing; stepping the picker pins
// it to a listed subscription, and enter launches on that one.
func TestTheClearedPanePinsAChosenSubscription(t *testing.T) {
	m := drainedBoard(t)
	withAccountTools(m)
	m.selectTool("claude")
	m.cleared = clearedState{}
	if got := m.clearedAccount(); got != "" {
		t.Fatalf("a fresh pane pins %q, want auto", got)
	}
	m.handleClearedKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if len(m.cleared.accounts) < 2 || m.cleared.accounts[0] != accountAuto {
		t.Fatalf("listed subscriptions %v, want auto then the accounts", m.cleared.accounts)
	}
	want := m.cleared.accounts[1]
	if got := m.clearedAccount(); got != want {
		t.Fatalf("one step down pins %q, want %q", got, want)
	}
	m.handleClearedKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.form.account != want {
		t.Fatalf("enter launched on %q, want %q", m.form.account, want)
	}
	m.handleClearedKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.selectedToolName() != "claude" && m.clearedAccount() != "" {
		t.Fatal("changing the CLI kept the last CLI's subscription")
	}
}
