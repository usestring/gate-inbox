package ui

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Off unless the operator asked for it, and only inside a drain: outside
// triage there is no queue to proceed along.
func TestAutoProceedIsOffAndScopedToADrain(t *testing.T) {
	m := &Model{}
	for _, c := range []struct {
		name         string
		auto, triage bool
		mode         mode
		want         bool
	}{
		{"default", false, true, modeFocus, false},
		{"on, in a focused drain", true, true, modeFocus, true},
		{"on, but not in triage", true, false, modeFocus, false},
		{"on, but back on the list", true, true, modeList, false},
	} {
		m.autoProceed, m.triage, m.mode = c.auto, c.triage, c.mode
		if got := m.autoProceeds(); got != c.want {
			t.Fatalf("%s: autoProceeds = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAutoProceedDefaultsOnAndPersists(t *testing.T) {
	m := buildModel(t)
	if !storedAutoProceed(m.store) {
		t.Fatal("a fresh store did not come up with auto proceed on")
	}
	if !m.autoProceed {
		t.Fatal("a fresh model came up with auto proceed off")
	}
	m.openSettings()
	m.settings.field = settingsFieldAutoProceed
	m.cycleSetting(1)
	m.saveAndCloseSettings()
	if m.autoProceed {
		t.Fatal("the model did not pick up the new setting")
	}
	if storedAutoProceed(m.store) {
		t.Fatalf("auto proceed off was not persisted: %s", m.errBar.text)
	}
	m.openSettings()
	m.settings.field = settingsFieldAutoProceed
	m.cycleSetting(-1)
	m.saveAndCloseSettings()
	if !m.autoProceed || !storedAutoProceed(m.store) {
		t.Fatal("auto proceed did not go back on")
	}
}

// An install that predates the on-by-default flip carries an explicit "off"
// that nobody chose: saveSettings writes every field on every save, so
// changing the theme once was enough to write it. The flip has to reach that
// store, and has to reach it exactly once, so an off chosen afterwards stays.
func TestAutoProceedFlipsAStoredOffOnceAndThenLeavesItAlone(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(autoProceedDefaultSetting, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetSetting(autoProceedSetting, "off"); err != nil {
		t.Fatal(err)
	}
	if !storedAutoProceed(m.store) {
		t.Fatal("the flip did not reach a store carrying an incidental off")
	}
	if err := m.store.SetSetting(autoProceedSetting, "off"); err != nil {
		t.Fatal(err)
	}
	if storedAutoProceed(m.store) {
		t.Fatal("the flip ran twice and overrode an off the operator chose")
	}
}

// stageDialog poses the focused pane as a session stopped on a permission
// dialog, caret on the marker, using the test config's hooked tool -- the one
// carrying a prompt cutoff and a waiting rule to read it with.
func stageDialog(m *Model, sessID string) {
	for i := range m.sessions {
		m.sessions[i].Tool = "claude-hooked"
	}
	m.rebuildRows()
	m.preview = strings.Join([]string{
		"  Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"  Enter to confirm · Esc to cancel",
	}, "\n") + "\n"
	m.pane.forID = sessID
	m.pane.box.height, m.pane.box.width = 5, 80
	m.pane.cursor = paneCursor{x: 0, y: 1, ok: true}
}

// drainOnDialog is a triage drain with auto-proceed on, focused on "ask"
// stopped at a permission dialog, with "next" waiting behind it.
func drainOnDialog(t *testing.T, auto bool) *Model {
	t.Helper()
	m := buildModel(t)
	m.autoProceed = auto
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"next": status.Waiting,
	})
	m.triage = true
	m.rebuildRows()
	m.enterFocusOn(t, "ask")
	stageDialog(m, focusedID(t, m))
	return m
}

// logHookEvent appends one line to a session's hook log, as its hooks would.
func logHookEvent(t *testing.T, m *Model, id, line string) {
	t.Helper()
	path := m.hooks.StatusFile(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// lookForLanding runs one look for the pending answer and applies it, which
// is what the tick does off the event loop.
func lookForLanding(t *testing.T, m *Model) {
	t.Helper()
	pending := onlyLanding(t, m)
	m.applyLandingCheck(landingCheckMsg{id: pending.sess.ID, gen: pending.gen, verdict: pending.probe.look()})
}

// landAnswer decides the answer pending for id as seen, for the tests about
// what landing does rather than how it is seen; landing_test.go covers that.
func landAnswer(t *testing.T, m *Model, id string) tea.Cmd {
	t.Helper()
	pending, ok := m.landings[id]
	if !ok {
		t.Fatalf("no answer pending for %s", id)
	}
	return m.applyLandingCheck(landingCheckMsg{id: id, gen: pending.gen, verdict: landingSeen})
}

// onlyLanding is the one answer pending on the board.
func onlyLanding(t *testing.T, m *Model) *pendingLanding {
	t.Helper()
	if len(m.landings) != 1 {
		t.Fatalf("%d answers pending, want one", len(m.landings))
	}
	for _, pending := range m.landings {
		return pending
	}
	return nil
}

func pressEnter(m *Model) *Model {
	updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	return updated.(*Model)
}

func drainOnComposer(t *testing.T) *Model {
	t.Helper()
	m := drainOnDialog(t, true)
	stageComposer(m)
	return m
}

func stageComposer(m *Model) {
	for i := range m.sessions {
		m.sessions[i].Status = status.Idle
	}
	m.rebuildRows()
	m.preview = "❯ go on\n"
	m.pane.cursor = paneCursor{x: 7, y: 0, ok: true}
}

func pressDialogKey(m *Model) *Model {
	updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: '1', Text: "1"})
	return updated.(*Model)
}

func TestEnterHandsOverAtOnce(t *testing.T) {
	m := drainOnComposer(t)
	askID := focusedID(t, m)
	m = pressEnter(m)
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("Enter focused %q want %q", got, "next")
	}
	nextID := focusedID(t, m)
	if m.handoverTrace.to != nextID {
		t.Fatal("the handover is not timing the next session's first frame")
	}
	m.noteHandoverFrame(nextID)
	if m.handoverTrace.to != "" {
		t.Fatal("the handover frame was logged but its trace stayed armed")
	}
	logHookEvent(t, m, askID, "working UserPromptSubmit")
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("the answer landing moved the drain again, to %q", got)
	}
	if len(m.landings) != 0 {
		t.Fatal("the landing stayed pending after it was seen")
	}
	if m.latestSubmission.sessionID != askID {
		t.Fatal("a landed answer was not recorded as a submission")
	}
}

// The session an Enter hands over is captured at once rather than after the
// settle a cursor walking the rail waits out, and the pane left behind is not
// chased: the next pane's first frame is the one the operator reads.
func TestEnterCapturesTheNextPaneAtOnce(t *testing.T) {
	m := drainOnComposer(t)
	updated, cmd := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	nextID := focusedID(t, m)
	msgs := make(chan tea.Msg, 64)
	go func() { msgs <- cmd() }()
	deadline := time.After(previewSettle * 4)
	for {
		select {
		case msg := <-msgs:
			switch msg := msg.(type) {
			case tea.BatchMsg:
				for _, sub := range msg {
					if sub != nil {
						go func() { msgs <- sub() }()
					}
				}
			case previewSettleMsg:
				t.Fatal("the handover waited out the cursor's settle before capturing")
			case previewMsg:
				if msg.chase {
					t.Fatal("the handover chased the pane it left")
				}
				if msg.sessID == nextID {
					return
				}
			default:
				// Bubble Tea uses an unexported slice of commands for a
				// sequence. The handover captures the pane before leaving.
				sequence := reflect.ValueOf(msg)
				commandSlice := reflect.TypeFor[[]tea.Cmd]()
				if sequence.IsValid() && sequence.CanConvert(commandSlice) {
					go func() {
						for _, sub := range sequence.Convert(commandSlice).Interface().([]tea.Cmd) {
							msgs <- sub()
						}
					}()
				}
			}
		case <-deadline:
			t.Fatal("no capture of the next pane arrived")
		}
	}
}

// An Enter that answered nothing hands its session back to the queue as soon
// as the check gives up on it, rather than a poll later.
func TestAnEnterThatLandsNothingReturnsToTheQueue(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(map[bool]string{true: "refused", false: "timed out"}[refused], func(t *testing.T) {
			m := drainOnComposer(t)
			ask, _ := m.selected()
			m = pressEnter(m)
			if !m.isMuted(ask) {
				t.Fatal("the session handed over on Enter was not muted")
			}
			if refused {
				pending := onlyLanding(t, m)
				m.applyLandingCheck(landingCheckMsg{id: ask.ID, gen: pending.gen, verdict: landingRefused})
			} else {
				onlyLanding(t, m).deadline = time.Now().Add(-time.Millisecond)
			}
			if !refused {
				lookForLanding(t, m)
			}
			if len(m.landings) != 0 {
				t.Fatal("the landing outlived its verdict")
			}
			if m.isMuted(ask) {
				t.Fatal("an answer that never landed kept its session out of the queue")
			}
			if m.latestSubmission.sessionID != "" {
				t.Fatal("an answer that never landed was recorded as a submission")
			}
			if got := focusedName(t, m); got != "next" {
				t.Fatalf("giving up on the answer moved focus to %q", got)
			}
		})
	}
}

// The point of the setting: answering the dialog is the whole gesture, and
// the next session that needs somebody comes up by itself -- once the agent
// is seen to have taken the answer.
func TestAutoProceedHandsOverOnceTheAnswerLands(t *testing.T) {
	m := drainOnDialog(t, true)
	askID := focusedID(t, m)
	m = pressDialogKey(m)
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("the key alone handed the session over to %q", got)
	}
	recordDialogResult(t, m, askID, "answered")
	lookForLanding(t, m)
	if m.mode != modeFocus {
		t.Fatalf("answering dropped out of the queue: %s", m.errBar.text)
	}
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("after the answer landed, focused %q want %q", got, "next")
	}
	if len(m.landings) != 0 {
		t.Fatal("the landing stayed pending after it was seen")
	}
	if m.latestSubmission.sessionID != askID {
		t.Fatal("a landed answer was not recorded as a submission")
	}
}

// Nothing seen inside the window is the key not having answered anything,
// and the operator stays where they are.
func TestAutoProceedStaysWhenNothingLands(t *testing.T) {
	m := drainOnDialog(t, true)
	m = pressDialogKey(m)
	lookForLanding(t, m)
	if len(m.landings) == 0 {
		t.Fatal("a look with nothing to see gave up before the window closed")
	}
	onlyLanding(t, m).deadline = time.Now().Add(-time.Millisecond)
	lookForLanding(t, m)
	if len(m.landings) != 0 {
		t.Fatal("the landing outlived its window")
	}
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("an answer that never landed handed the session over to %q", got)
	}
	if m.latestSubmission.sessionID != "" {
		t.Fatal("an answer that never landed was recorded as a submission")
	}
}

// A dialog that gives way to another dialog, or a turn that stops without the
// call, is the answer not having gone through: the operator is still needed.
func TestAutoProceedStaysOnARefusalOrANewDialog(t *testing.T) {
	for _, line := range []string{"waiting Notification", "waiting PreToolUse", "finished Stop"} {
		t.Run(line, func(t *testing.T) {
			m := drainOnDialog(t, true)
			askID := focusedID(t, m)
			m = pressDialogKey(m)
			logHookEvent(t, m, askID, line)
			logHookEvent(t, m, askID, "working PostToolUse")
			lookForLanding(t, m)
			if len(m.landings) != 0 {
				t.Fatal("a refusal left the landing pending")
			}
			if got := focusedName(t, m); got != "ask" {
				t.Fatalf("a refused answer handed the session over to %q", got)
			}
		})
	}
}

// With the setting turned off the answer still lands, and the operator stays
// where they are. Off is no longer the default, so the test says so itself
// rather than leaning on a fresh model being off.
func TestWithoutAutoProceedAnsweringStaysPut(t *testing.T) {
	m := drainOnDialog(t, false)
	askID := focusedID(t, m)
	m = pressEnter(m)
	recordDialogResult(t, m, askID, "answered")
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("without the setting the answer moved to %q", got)
	}
	if m.latestSubmission.sessionID != askID {
		t.Fatal("the landed answer was not recorded without the setting")
	}
}

// A key after the answer is the operator still at work in the session, so
// the answer landing no longer carries them off it.
func TestAutoProceedStaysWhenTheOperatorKeepsTyping(t *testing.T) {
	m := drainOnDialog(t, true)
	askID := focusedID(t, m)
	m = pressDialogKey(m)
	updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyDown})
	m = updated.(*Model)
	recordDialogResult(t, m, askID, "answered")
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("an answer the operator typed on past handed the session over to %q", got)
	}
}

// Shift+enter is how a message takes a newline, so it arms nothing.
func TestAutoProceedArmsNothingOnAModifiedEnter(t *testing.T) {
	m := drainOnDialog(t, true)
	updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	m = updated.(*Model)
	if len(m.landings) != 0 {
		t.Fatal("shift+enter armed a landing")
	}
}

// Num Lock and Caps Lock are lock states, not modifiers: Enter with them on
// still answers.
func TestAutoProceedArmsOnEnterWithLocksOn(t *testing.T) {
	m := drainOnDialog(t, true)
	updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModNumLock | tea.ModCapsLock})
	m = updated.(*Model)
	if len(m.landings) == 0 {
		t.Fatal("enter with num lock and caps lock on armed no landing")
	}
}

// The key that pulls a scrolled-back pane down to its live bottom cannot be
// read as answering the dialog on screen: the frame was history. It arms as
// a composer key, which a tool call finishing does not land.
func TestAutoProceedStaysPutOnAScrolledBackPane(t *testing.T) {
	m := drainOnDialog(t, true)
	askID := focusedID(t, m)
	m.focusScroll = 3
	m = pressEnter(m)
	logHookEvent(t, m, askID, "working PostToolUse")
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("a key read off a scrolled-back frame handed the session over to %q", got)
	}
}

// A mute keyed to the landing holds through a poll listed after it that still
// reads the question just answered: the agent has taken the answer and its
// hooks have not said so yet, so handing the row over puts the operator in a
// session already at work. It lapses after settleHold whatever the session
// reads, so a turn the board never sees cannot hide it for the rest of the
// drain.
func TestLandedMuteHoldsUntilTheTurnOrTheHold(t *testing.T) {
	m := drainOnDialog(t, true)
	askID := focusedID(t, m)
	m = pressEnter(m)
	recordDialogResult(t, m, askID, "answered")
	lookForLanding(t, m)
	ask, ok := m.sessionByID(askID)
	if !ok {
		t.Fatal("ask left the board")
	}
	mark := m.muted[askID]
	if mark.settle.IsZero() {
		t.Fatal("the handover's mute was not keyed to the landing")
	}
	updated, _ := m.Update(refreshMsg{sessions: m.sessions, listedAt: mark.settle.Add(-time.Millisecond)})
	m = updated.(*Model)
	if !m.isMuted(ask) {
		t.Fatal("a poll listed before the landing lifted its mute")
	}
	updated, _ = m.Update(refreshMsg{sessions: m.sessions, listedAt: mark.settle.Add(time.Millisecond)})
	m = updated.(*Model)
	if !m.isMuted(ask) {
		t.Fatal("a poll still reading the answered question lifted the mute")
	}
	updated, _ = m.Update(refreshMsg{sessions: m.sessions, listedAt: mark.settle.Add(settleHold)})
	m = updated.(*Model)
	if m.isMuted(ask) {
		t.Fatal("the mute outlived the hold, though no turn was ever seen")
	}
}

func focusedID(t *testing.T, m *Model) string {
	t.Helper()
	sess, ok := m.selected()
	if !ok {
		t.Fatal("nothing is selected")
	}
	return sess.ID
}

func TestSubmissionHonorsNextSessionOutsideTriage(t *testing.T) {
	for _, state := range []string{status.Idle, status.Waiting} {
		for _, tc := range []struct {
			name  string
			auto  bool
			leave string
			want  string
		}{
			{"advance enabled", true, leaveToNext, "next"},
			{"auto proceed disabled", false, leaveToNext, "answered"},
			{"return to list selected", true, leaveToList, "answered"},
		} {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				m := buildModel(t)
				m.autoProceed, m.leaveMode = tc.auto, tc.leave
				liveTriageFleet(t, m, map[string]string{
					"answered": state,
					"next":     status.Waiting,
					"busy":     status.Working,
				})
				m.rebuildRows()
				m.enterFocusOn(t, "answered")
				id := focusedID(t, m)
				stageDialog(m, id)
				if state == status.Idle {
					m.preview = "❯ go on\n"
					m.pane.cursor = paneCursor{x: 7, y: 0, ok: true}
				}
				if m.triage {
					t.Fatal("the fixture armed triage")
				}

				m = pressEnter(m)
				wantBefore := tc.want
				if state == status.Waiting {
					wantBefore = "answered"
				}
				if got := focusedName(t, m); got != wantBefore {
					t.Fatalf("Enter focused %q, want %q", got, wantBefore)
				}
				if state == status.Waiting {
					recordDialogResult(t, m, id, "answered")
				} else {
					logHookEvent(t, m, id, "working UserPromptSubmit")
				}
				lookForLanding(t, m)
				if m.latestSubmission.sessionID != id {
					t.Fatal("the submitted answer was not accepted")
				}
				if m.mode != modeFocus || focusedName(t, m) != tc.want {
					t.Fatalf("after submission focused %q in mode %v, want %q", focusedName(t, m), m.mode, tc.want)
				}
				if m.triage {
					t.Fatal("submitting enabled triage")
				}
			})
		}
	}
}

func TestEarlyHandoverPreservesTheNextFinishedAlert(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"done": status.Finished, "next": status.Waiting})
	m.autoProceed, m.triage = true, true
	m.rebuildRows()
	m.enterFocusOn(t, "done")
	id := focusedID(t, m)
	if m.heldAckID != id {
		t.Fatal("the finished session did not hold its acknowledgement")
	}
	updated, cmd := m.handleFocusKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	if focusedName(t, m) != "next" {
		t.Fatal("Enter did not hand over immediately")
	}
	for _, state := range []string{status.Working, status.Finished} {
		if err := m.store.UpdateStatus(id, state); err != nil {
			t.Fatal(err)
		}
	}
	runStoreCmd(t, cmd)
	if got := storedSession(t, m, "done"); got.Status != status.Finished || got.Acked {
		t.Fatalf("the next turn lost its alert: status %q acked %v", got.Status, got.Acked)
	}
}

func TestFailedEarlyComposerHandoverResumesTheWaitingQueue(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(map[bool]string{true: "refused", false: "timed out"}[refused], func(t *testing.T) {
			m := buildModel(t)
			liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
			m.autoProceed, m.triage = true, true
			m.rebuildRows()
			m.enterFocusOn(t, "ask")
			id := focusedID(t, m)
			stageComposer(m)
			m = pressEnter(m)
			if m.mode != modeList || !m.triageResume {
				t.Fatal("the still-waiting session should leave the drain armed on the list")
			}
			for i := range m.sessions {
				m.sessions[i].Status = status.Waiting
			}
			m.rebuildRows()
			pending := onlyLanding(t, m)
			verdict := landingPending
			if refused {
				verdict = landingRefused
			} else {
				pending.deadline = time.Now().Add(-time.Millisecond)
			}
			cmd := m.applyLandingCheck(landingCheckMsg{id: id, gen: pending.gen, verdict: verdict})
			if cmd == nil || m.mode != modeFocus || focusedID(t, m) != id {
				t.Fatal("the failed answer did not immediately reopen the lone session")
			}
			if m.triageResume || len(m.landings) != 0 || m.latestSubmission.sessionID != "" {
				t.Fatal("the failed answer left stale drain or submission state")
			}
		})
	}
}

func TestModelCommandsStayInTriageUntilAPromptLands(t *testing.T) {
	for _, command := range []string{"/model", "/model fast", "/status"} {
		t.Run(command, func(t *testing.T) {
			m := drainOnComposer(t)
			id := focusedID(t, m)
			for i := range m.sessions {
				m.sessions[i].Tool = "quietchat"
			}
			m.rebuildRows()
			// The command goes in as printf's argument: typed into the
			// format, the shell's echo of the command line would already
			// match the wait, and Enter would read a pane printf had not
			// drawn yet.
			printInPane(t, m, id, `\n› %s`, "'"+command+"'", "\n› "+command+"\n")
			m = pressEnter(m)
			if m.mode != modeFocus || focusedID(t, m) != id || m.isMuted(onlyLanding(t, m).sess) {
				t.Fatal("a CLI command advanced triage before the agent took a prompt")
			}
			if onlyLanding(t, m).early {
				t.Fatal("a CLI command used the immediate composer handover")
			}
			landAnswer(t, m, id)
			if focusedName(t, m) != "next" {
				t.Fatal("a slash command that became an agent prompt did not advance triage")
			}
		})
	}
}

func TestIdleSwitchDefaultsOnAndPersists(t *testing.T) {
	m := buildModel(t)
	if !m.idleSwitch || !storedIdleSwitch(m.store) {
		t.Fatal("a fresh store did not come up with the idle switch on")
	}
	m.openSettings()
	m.settings.field = settingsFieldIdleSwitch
	m.cycleSetting(1)
	m.saveAndCloseSettings()
	if m.idleSwitch || storedIdleSwitch(m.store) {
		t.Fatalf("idle switch off was not applied and persisted: %s", m.errBar.text)
	}
	m.openSettings()
	m.settings.field = settingsFieldIdleSwitch
	m.cycleSetting(-1)
	m.saveAndCloseSettings()
	if !m.idleSwitch || !storedIdleSwitch(m.store) {
		t.Fatal("idle switch did not go back on")
	}
}

// Off, a long-idle operator in a focused session is left where they are.
func TestIdleSwitchOffNeverMovesTheOperator(t *testing.T) {
	m := &Model{mode: modeFocus, lastInteractionAt: time.Now().Add(-time.Hour)}
	if cmd := m.handOverOnIdle(time.Now()); cmd != nil {
		t.Fatal("handOverOnIdle moved the operator with the idle switch off")
	}
}

// A session that needs a person is only half of what the idle switch asks:
// the other half is whether anybody is still reading. Scrolling is a key and
// reading is what comes after it, so an operator three minutes into a
// scrolled-back pane looks exactly like an empty chair, and a permission
// prompt arriving in another session used to take the pane out from under
// them. Back at the live bottom the switch is what its setting says again.
func TestIdleSwitchLeavesAReaderOnThePaneTheyScrolled(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"reading": status.Working,
		"ask":     status.Waiting,
	})
	m.rebuildRows()
	m.enterFocusOn(t, "reading")
	if !m.idleSwitch {
		t.Fatal("the idle switch is off, so nothing here is being tested")
	}
	if name := focusedName(t, m); name != "reading" {
		t.Fatalf("focusing the reader landed on %q", name)
	}
	m.lastInteractionAt = time.Now().Add(-time.Hour)
	m.pane.history = 200
	m.scrollFocusLines(-focusScrollStep * 2)
	if !m.scrolledBack() {
		t.Fatal("the focused pane did not scroll back, so there is no reader to leave alone")
	}
	if cmd := m.handOverOnIdle(time.Now()); cmd != nil {
		t.Fatal("the idle switch took the pane from an operator reading its scrollback")
	}
	if name := focusedName(t, m); name != "reading" {
		t.Fatalf("the reader was moved to %q", name)
	}

	m.scrollFocusLines(focusScrollStep * 2)
	if m.scrolledBack() {
		t.Fatal("the pane is still scrolled back after returning to its live bottom")
	}
	if cmd := m.handOverOnIdle(time.Now()); cmd == nil {
		t.Fatal("the idle switch stopped handing over once the reader was back at the live bottom")
	}
	if name := focusedName(t, m); name != "ask" {
		t.Fatalf("the idle switch handed over to %q, want the session needing a person", name)
	}
}

// The other way an operator reads a session: the conversation scrolled up
// past the newest turn, with the pane it came from live underneath.
func TestIdleSwitchLeavesAConversationReaderAlone(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"reading": status.Working,
		"ask":     status.Waiting,
	})
	m.rebuildRows()
	m.enterFocusOn(t, "reading")
	m.lastInteractionAt = time.Now().Add(-time.Hour)
	m.conversation = &conversationView{offset: 12}
	m.focusView = focusViewConversation
	if cmd := m.handOverOnIdle(time.Now()); cmd != nil {
		t.Fatal("the idle switch moved an operator reading back through the conversation")
	}
	m.conversation.offset = 0
	if cmd := m.handOverOnIdle(time.Now()); cmd == nil {
		t.Fatal("the idle switch stopped handing over once the conversation was back at its newest turn")
	}
}

// F3 back to the terminal keeps the conversation's offset, but a transcript
// that is off screen is not being read and must not hold the idle switch.
func TestIdleSwitchIgnoresAHiddenScrolledConversation(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"reading": status.Working,
		"ask":     status.Waiting,
	})
	m.rebuildRows()
	m.enterFocusOn(t, "reading")
	m.lastInteractionAt = time.Now().Add(-time.Hour)
	m.conversation = &conversationView{offset: 12}
	m.focusView = focusViewTerminal
	if m.showsConversation() {
		t.Fatal("the conversation is on screen, so this does not test a hidden one")
	}
	if cmd := m.handOverOnIdle(time.Now()); cmd == nil {
		t.Fatal("a hidden, scrolled conversation kept the idle switch from handing over")
	}
	if name := focusedName(t, m); name != "ask" {
		t.Fatalf("the idle switch handed over to %q, want the session needing a person", name)
	}
}

// The mirror case: terminal scrollback left behind when F3 brings the
// conversation up. Scrolling now moves the conversation, so the hidden
// offset could never be cleared.
func TestIdleSwitchIgnoresHiddenTerminalScrollback(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"reading": status.Working,
		"ask":     status.Waiting,
	})
	m.rebuildRows()
	m.enterFocusOn(t, "reading")
	m.lastInteractionAt = time.Now().Add(-time.Hour)
	m.pane.history = 200
	m.scrollFocusLines(-focusScrollStep * 2)
	if !m.scrolledBack() {
		t.Fatal("the focused pane did not scroll back, so there is no hidden offset to ignore")
	}
	m.conversation = &conversationView{}
	m.focusView = focusViewConversation
	if !m.showsConversation() {
		t.Fatal("the conversation is not on screen, so this does not test hidden scrollback")
	}
	if cmd := m.handOverOnIdle(time.Now()); cmd == nil {
		t.Fatal("hidden terminal scrollback kept the idle switch from handing over")
	}
	if name := focusedName(t, m); name != "ask" {
		t.Fatalf("the idle switch handed over to %q, want the session needing a person", name)
	}
}

func TestCodexEnterWaitsForSubmission(t *testing.T) {
	for _, pane := range []string{
		"Select an option\n  › 1. Continue\n    2. Stop\n",
		"Select model\n  › 1. Default\n    2. Fast\n",
		"› \n",
		"› Continue with the fix\n",
	} {
		t.Run(strings.TrimSpace(pane), func(t *testing.T) {
			m := drainOnComposer(t)
			id := focusedID(t, m)
			tool := m.cfg.Tools["quietchat"]
			tool.SessionStore = search.ToolCodex
			m.cfg.Tools["quietchat"] = tool
			for i := range m.sessions {
				m.sessions[i].Tool = "quietchat"
				if m.sessions[i].ID == id {
					m.sessions[i].AgentSessionID = "choice"
				}
			}
			m.rebuildRows()
			root := t.TempDir()
			path := filepath.Join(root, "rollout-choice.jsonl")
			appendLandingRecord(t, path, `{"payload":{"type":"message","role":"assistant","content":[]}}`)
			m.landingLocator = search.NewLocator("", root)
			m.preview = pane

			m = pressEnter(m)
			pending := onlyLanding(t, m)
			if focusedID(t, m) != id || pending.early || m.isMuted(pending.sess) {
				t.Fatal("Codex Enter advanced before any submission")
			}
			lookForLanding(t, m)
			if focusedID(t, m) != id || m.latestSubmission.sessionID != "" {
				t.Fatal("an unsubmitted Codex choice was recorded as an answer")
			}
			appendLandingRecord(t, path, `{"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue with the fix"}]}}`)
			lookForLanding(t, m)
			if focusedName(t, m) != "next" || m.latestSubmission.sessionID != id {
				t.Fatal("Codex's recorded submission did not advance the queue")
			}
		})
	}
}

func TestTriageAdvancesWhenAnAdoptedCodexPaneIsNowOpenCode(t *testing.T) {
	m := buildModel(t)
	m.cfg.Tools["codex"] = config.Tool{SessionStore: search.ToolCodex}
	m.engine = liveEngine(t)
	m.triage, m.autoProceed = true, true
	dir := t.TempDir()
	ask := store.Session{
		ID: newID(), Name: "ask", Tool: "codex", Status: status.Idle, Cwd: dir,
		TmuxSocket: "default", CreatedAt: time.Now(), LastStatusAt: time.Now(),
	}
	next := store.Session{ID: newID(), Name: "next", Tool: "codex", Status: status.Waiting, Cwd: dir}
	const composer = "  ┃\n  ┃  Build auto · Example Model\n  ╹▀▀▀▀\n"
	script := `printf '%s' '` + "  ┃  Continue with the fix\n" + composer + `   shift+tab agents  ctrl+p commands


                                      2.3.0
'
read -r input
printf '\033[2J\033[H%s' '` + composer + `   ⬝⬝⬝⬝ esc interrupt        ctrl+p commands
'
exec cat
`
	path := filepath.Join(dir, "opencode-pane.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		session store.Session
		command string
	}{{ask, "bash " + path}, {next, "cat"}} {
		if err := m.tmux.Create(fixture.session.ID, dir, fixture.command, nil, 100, 30); err != nil {
			t.Fatal(err)
		}
		if err := m.store.CreateSession(fixture.session); err != nil {
			t.Fatal(err)
		}
		m.sessions = append(m.sessions, fixture.session)
	}
	m.rebuildRows()
	m.enterFocusOn(t, "ask")
	waitForPaneText(t, m, ask.ID, "2.3.0")

	m = pressEnter(m)
	if focusedID(t, m) != ask.ID || m.latestSubmission.sessionID != "" {
		t.Fatal("Enter advanced before any submission was observed")
	}
	waitForPaneText(t, m, ask.ID, "esc interrupt")
	lookForLanding(t, m)
	if focusedName(t, m) != "next" || m.latestSubmission.sessionID != ask.ID {
		t.Fatal("OpenCode started working, but triage stayed on the adopted pane")
	}
}
