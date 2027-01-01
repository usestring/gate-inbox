package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// finishWindowModel is a triage board of n finished Claude rows with live
// panes, the finish check on with close-out, and a clock the test moves.
func finishWindowModel(t *testing.T, n int) (*Model, *time.Time) {
	t.Helper()
	m := buildModel(t)
	now := time.Now()
	m.clock = func() time.Time { return now }
	for i := range n {
		sess := store.Session{ID: fmt.Sprintf("rest-%d", i), Name: fmt.Sprintf("rest-%d", i), Tool: "claude", Cwd: t.TempDir(),
			Status: status.Finished, CreatedAt: now, LastStatusAt: now.Add(-time.Duration(n-i) * time.Minute)}
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
		if err := m.tmux.Create(sess.ID, sess.Cwd, "cat", nil, 80, 24); err != nil {
			t.Fatal(err)
		}
	}
	loadStoredRows(t, m)
	m.triage = true
	// Stored, not only set on the model: a switch on only by default holds its
	// first send for the notice (defaultnotice.go).
	m.jevFinishCheck = true
	if err := m.store.SetSetting(store.FinishCheckSetting, "on"); err != nil {
		t.Fatal(err)
	}
	m.refreshFinishCheckWaits()
	m.cfg.FinishCheck.Closeout = new(true)
	m.jevSavedKey, m.clefSavedKey = "fake-saved-jev-key", "fake-saved-clef-key"
	if m.conversation == nil {
		m.conversation = &conversationView{}
	}
	m.rebuildRows()
	if !m.finishHoldActive() {
		t.Fatal("the hold is off on a board set up for it")
	}
	return m, &now
}

// markChecked records a finish as read and answered, as applyJevFinish leaves it.
func markChecked(m *Model, ids ...string) {
	if m.jevFinish.checked == nil {
		m.jevFinish.checked = map[string]string{}
	}
	for _, id := range ids {
		sess, _ := m.sessionByID(id)
		m.jevFinish.checked[id] = jevFinishIdentity(sess)
	}
}

func setRowStatus(m *Model, id, st string) {
	for i := range m.sessions {
		if m.sessions[i].ID == id {
			m.sessions[i].Status = st
		}
	}
	m.rebuildRows()
}

func windowIDs(m *Model) []string {
	var ids []string
	for _, sess := range m.finishWindow() {
		ids = append(ids, sess.ID)
	}
	return ids
}

func TestFinishCheckReadsTheDrainWindowFirst(t *testing.T) {
	m, _ := finishWindowModel(t, triageWarmAhead+2)
	window := windowIDs(m)
	if len(window) != triageWarmAhead {
		t.Fatalf("window = %v, want %d rows", window, triageWarmAhead)
	}
	// Put a row the drain reaches later first in list order: the check still
	// reads the window first, in the drain's order.
	var outside store.Session
	for _, sess := range m.sessions {
		if !m.inFinishWindow(sess.ID) {
			outside = sess
		}
	}
	for i, sess := range m.sessions {
		if sess.ID == outside.ID {
			m.sessions[0], m.sessions[i] = m.sessions[i], m.sessions[0]
		}
	}
	m.rebuildRows()
	for _, want := range windowIDs(m) {
		got, _, ok := m.jevFinishCandidate()
		if !ok || got.ID != want {
			t.Fatalf("candidate = %q, want window row %q", got.ID, want)
		}
		markChecked(m, want)
	}
	if got, _, ok := m.jevFinishCandidate(); !ok || got.ID != outside.ID {
		t.Fatalf("with the window read, candidate = %q, want %q", got.ID, outside.ID)
	}
}

func TestDrainPassesOverAHeadRowUntilItsCheckAnswers(t *testing.T) {
	m, _ := finishWindowModel(t, 2)
	window := windowIDs(m)
	head, second := window[0], window[1]
	markChecked(m, second)

	if next, ok := m.nextTriageHandover(""); !ok || m.rows[next.row].sess.ID != second {
		t.Fatalf("marker does not name the row the drain hands over")
	}
	if cmd := m.advanceTriage(""); cmd == nil || m.mode != modeFocus || focusedName(t, m) != second {
		t.Fatalf("drain did not pass over the held head: mode %v", m.mode)
	}
	// The held row stays in the window the check reads.
	if !m.inFinishWindow(head) {
		t.Fatalf("held head %q left the window %v", head, windowIDs(m))
	}
	if got, _, ok := m.jevFinishCandidate(); !ok || got.ID != head {
		t.Fatalf("candidate = %q, want the held head", got.ID)
	}
}

func TestDrainHoldIsBoundedAndHandsOverWhenOnlyHeldRowsRemain(t *testing.T) {
	m, now := finishWindowModel(t, 1)
	head := m.sessions[0]
	start := *now
	if cmd := m.advanceTriage(""); cmd == nil || m.mode != modeList || m.replies.hold == nil {
		t.Fatalf("drain did not wait on the held row: mode %v", m.mode)
	}
	until := m.finishHoldUntil(head, start, false)
	if until.IsZero() || until.After(start.Add(finishHoldLimit)) {
		t.Fatalf("hold ends %v, want within %v", until.Sub(start), finishHoldLimit)
	}
	*now = start.Add(finishHoldLimit)
	if cmd := m.resumeReplyTriage(); cmd == nil || m.mode != modeFocus || focusedName(t, m) != head.Name {
		t.Fatalf("held row never reached the operator at the bound: mode %v", m.mode)
	}
}

func TestDrainHandsOverAHeldRowWhenItCannotWait(t *testing.T) {
	m, _ := finishWindowModel(t, 1)
	m.mode = modeForm
	if cmd := m.advanceTriage(""); cmd == nil || m.mode != modeFocus {
		t.Fatalf("drain stranded the held row while it could not wait: mode %v", m.mode)
	}
}

func TestDrainResumesWhenTheCheckAnswers(t *testing.T) {
	m, _ := finishWindowModel(t, 1)
	head := m.sessions[0]
	if cmd := m.advanceTriage(""); cmd == nil || m.replies.hold == nil {
		t.Fatal("drain did not wait on the held row")
	}
	identity := jevFinishIdentity(head)
	m.jevFinish.checked = map[string]string{head.ID: identity}
	m.jevFinish.busy, m.jevFinish.inFlight = true, head.ID
	if until := m.finishHoldUntil(head, m.now(), false); until.IsZero() {
		t.Fatal("a check in flight is not held")
	}
	// An unreadable transcript answers with nothing asked.
	_, cmd := m.Update(jevFinishResultMsg{id: head.ID, identity: identity})
	if cmd == nil || m.mode != modeFocus || focusedName(t, m) != head.Name {
		t.Fatalf("drain did not go on once the check answered: mode %v", m.mode)
	}
}

func TestNoFinishHoldWhereTheCheckCannotHelp(t *testing.T) {
	for _, tc := range []struct {
		name    string
		disturb func(m *Model, sess *store.Session)
	}{
		{"check off", func(m *Model, _ *store.Session) { m.jevFinishCheck = false }},
		{"close-out off", func(m *Model, _ *store.Session) { m.cfg.FinishCheck.Closeout = new(false) }},
		{"collect only", func(m *Model, _ *store.Session) { m.cfg.FinishCheck.CollectOnly = true }},
		{"no key", func(m *Model, _ *store.Session) { m.jevSavedKey, m.clefSavedKey = "", "" }},
		{"no transcripts", func(m *Model, _ *store.Session) { m.conversation = nil }},
		{"call failed", func(m *Model, sess *store.Session) {
			m.jevFinish.failed = map[string]jevFinishFailure{sess.ID: {identity: jevFinishIdentity(*sess), at: m.now(), tries: 1}}
		}},
		{"unreadable", func(m *Model, sess *store.Session) { markChecked(m, sess.ID) }},
		{"adopted pane", func(_ *Model, sess *store.Session) { sess.TmuxPaneID = "%42" }},
		{"background", func(_ *Model, sess *store.Session) { sess.Status = status.Background }},
		{"delegating", func(_ *Model, sess *store.Session) { sess.Status = status.Delegating }},
		{"opened", func(m *Model, sess *store.Session) { m.mode, m.focusedID = modeFocus, sess.ID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := finishWindowModel(t, 1)
			sess := m.sessions[0]
			if m.finishHoldUntil(sess, m.now(), false).IsZero() {
				t.Fatal("an unasked finish is not held")
			}
			tc.disturb(m, &sess)
			if !m.finishHoldUntil(sess, m.now(), false).IsZero() {
				t.Fatal("held a row the check cannot help")
			}
		})
	}
}

func TestBackgroundAndDelegatingRowsStayOutOfTheCheckInTheWindow(t *testing.T) {
	for _, st := range []string{status.Background, status.Delegating} {
		t.Run(st, func(t *testing.T) {
			m, _ := finishWindowModel(t, 1)
			sess := m.sessions[0]
			if _, ok := m.jevFinishDue(sess, true); !ok {
				t.Fatal("a finished window row is not due")
			}
			sess.Status = st
			if _, ok := m.jevFinishDue(sess, true); ok {
				t.Fatalf("a %s row in the window is due for a check", st)
			}
			// A check-in queued before the row moved on is dropped, not sent.
			m.jevFinish.pendingAsk = map[string]closeoutPendingAsk{sess.ID: {identity: jevFinishIdentity(sess), due: m.now()}}
			setRowStatus(m, sess.ID, st)
			if cmd := m.sendCloseoutAsk(sess.ID, true); cmd != nil {
				t.Fatalf("check-in sent to a %s row", st)
			}
			if _, pending := m.jevFinish.pendingAsk[sess.ID]; pending {
				t.Fatal("check-in still pending for a row that left its rest")
			}
		})
	}
}

func TestIdleRowInTheWindowIsCheckedOnce(t *testing.T) {
	m, _ := finishWindowModel(t, 1)
	id := m.sessions[0].ID
	setRowStatus(m, id, status.Idle)
	if !m.inFinishWindow(id) {
		t.Fatal("idle row is not in the drain's window")
	}
	got, identity, ok := m.jevFinishCandidate()
	if !ok || got.ID != id {
		t.Fatal("idle row in the window is not checked")
	}
	if cmd := m.checkFinishedWithJev(); cmd == nil {
		t.Fatal("no call for the idle row")
	}
	if m.jevFinish.inFlight != id || m.jevFinish.checked[id] != identity {
		t.Fatal("call for the idle row not recorded")
	}
	m.applyJevFinish(jevFinishResultMsg{id: id, identity: identity, asked: true, ok: true, digest: "d"})
	if _, _, ok := m.jevFinishCandidate(); ok {
		t.Fatal("idle row checked a second time")
	}
	if m.jevFinish.inFlight != "" || !m.finishHoldUntil(m.sessions[0], m.now(), false).IsZero() {
		t.Fatal("answered idle row still held")
	}
	// Outside triage an idle row is not checked at all.
	m.triage = false
	m.jevFinish.checked = nil
	if _, _, ok := m.jevFinishCandidate(); ok {
		t.Fatal("idle row checked outside the window")
	}
}

func TestCheckInGoesAtOnceInTheWindow(t *testing.T) {
	waiting := jevFinishVerdict{SameGoal: 0.9, Finished: 0.2, NeedsUser: 0.8}
	input := jevFinishInput{InitialRequest: "Export the report",
		Messages: []suggestMessage{{Role: "assistant", Text: "Which region should the export use?"}}}
	for _, inWindow := range []bool{true, false} {
		t.Run(fmt.Sprintf("window=%v", inWindow), func(t *testing.T) {
			m, _ := finishWindowModel(t, 1)
			m.triage = inWindow
			sess := m.sessions[0]
			cmd := m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: jevFinishIdentity(sess), ok: true, asked: true,
				input: input, verdict: waiting})
			if (cmd != nil) != inWindow {
				t.Fatalf("sent at once = %v, want %v", cmd != nil, inWindow)
			}
			if _, pending := m.jevFinish.pendingAsk[sess.ID]; pending == inWindow {
				t.Fatalf("pending = %v after the verdict", pending)
			}
			if inWindow && m.sendDueCloseoutAsks() != nil {
				t.Fatal("check-in sent twice for one rest")
			}
		})
	}
}

func TestChildRowsAreOutsideTheWindow(t *testing.T) {
	m, _ := finishWindowModel(t, 2)
	parent, child := m.sessions[0], m.sessions[1]
	for i := range m.sessions {
		if m.sessions[i].ID == child.ID {
			m.sessions[i].ParentID = parent.ID
			m.sessions[i].Status = status.Idle
		}
		if m.sessions[i].ID == parent.ID {
			m.sessions[i].Status = status.Working
		}
	}
	m.rebuildRows()
	if m.inFinishWindow(child.ID) {
		t.Fatalf("child row is in the window %v", windowIDs(m))
	}
	if got, _, ok := m.jevFinishCandidate(); ok {
		t.Fatalf("idle child %q checked", got.ID)
	}
	// A finished child under a live parent is the parent's to take in, so
	// the drain never holds for it.
	setRowStatus(m, child.ID, status.Finished)
	if m.inFinishWindow(child.ID) {
		t.Fatal("finished child is in the window")
	}
	m.advanceTriage("")
	if m.replies.hold != nil {
		t.Fatal("drain held for a child row")
	}
}

// A prompt the check sends arms a landing the drain walks past, but the
// landing lapses when the agent is not seen taking the line, and the row still
// reads finished: the drain keeps passing over it for a few seconds from the
// send, and not at all once the send failed.
func TestDrainHoldsARestItJustPrompted(t *testing.T) {
	input := jevFinishInput{InitialRequest: "Export the report",
		Messages: []suggestMessage{{Role: "assistant", Text: "Exported the first half."}}}
	for _, tc := range []struct {
		name    string
		verdict jevFinishVerdict
	}{
		{"close-out", jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.2}},
		{"check-in", jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.8}},
	} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failed=%v", tc.name, failed), func(t *testing.T) {
				m, now := finishWindowModel(t, 1)
				head := m.sessions[0]
				identity := jevFinishIdentity(head)
				m.jevFinish.checked = map[string]string{head.ID: identity}
				m.jevFinish.busy, m.jevFinish.inFlight = true, head.ID
				send := m.applyJevFinish(jevFinishResultMsg{id: head.ID, identity: identity, ok: true, asked: true,
					input: input, verdict: tc.verdict})
				armed := m.landings[head.ID]
				if send == nil || armed == nil {
					t.Fatal("the verdict sent no prompt")
				}
				var err error
				if failed {
					err = errors.New("tmux: no server running")
				}
				m.sentenceSent(head, armed.text, tc.name, time.Now(), armed, err)
				// The landing lapses unseen.
				m.dropLanding(head.ID)
				start := *now
				m.advanceTriage("")
				if failed {
					if m.mode != modeFocus || focusedName(t, m) != head.Name {
						t.Fatalf("a failed send still held the row: mode %v", m.mode)
					}
					return
				}
				if m.mode == modeFocus || m.replies.hold == nil {
					t.Fatalf("the drain opened the row it just prompted: mode %v", m.mode)
				}
				*now = start.Add(finishPromptHold)
				if cmd := m.resumeReplyTriage(); cmd == nil || m.mode != modeFocus || focusedName(t, m) != head.Name {
					t.Fatalf("a prompted row still at rest never reached the operator: mode %v", m.mode)
				}
			})
		}
	}
}

// Typing in an idle row is attending to it, as in a finished one: the check
// leaves that rest alone once the operator moves on.
func TestTypingInAnIdleRowKeepsTheCheckOff(t *testing.T) {
	m, _ := finishWindowModel(t, 1)
	id := m.sessions[0].ID
	setRowStatus(m, id, status.Idle)
	m.mode, m.focusedID = modeFocus, id
	m.noteFocusActivity()
	m.mode, m.focusedID = modeList, ""
	if got, _, ok := m.jevFinishCandidate(); ok {
		t.Fatalf("checked the idle row %q the operator typed in", got.ID)
	}
	if !m.finishHoldUntil(m.sessions[0], m.now(), false).IsZero() {
		t.Fatal("held the idle row the operator typed in")
	}
}

// An automatic prompt is pasted and submitted, which would send the
// operator's unsent draft with it: it is not sent over one.
func TestAutomaticPromptIsNotSentOverADraft(t *testing.T) {
	for name, prompt := range map[string]string{"close-out": closeoutPrompt, "check-in": closeoutAskPrompt} {
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "ready-tool")
			if err := m.tmux.Paste(sess.ID, "USERTEXT-stray"); err != nil {
				t.Fatalf("paste: %v", err)
			}
			settledPane(t, m, sess.ID, "USERTEXT-stray")
			cmd := m.sendSentence(sess, prompt, "“prompt”", true, false)
			if cmd == nil {
				t.Fatal("no send queued")
			}
			for _, msg := range runBatch(cmd) {
				m.Update(msg)
			}
			pane := settledPane(t, m, sess.ID, "USERTEXT-stray")
			if strings.Contains(pane, "Gate Inbox") {
				t.Fatalf("the prompt went over the draft:\n%s", pane)
			}
			if _, pending := m.landings[sess.ID]; pending {
				t.Fatal("a prompt left unsent still has a landing")
			}
			if !strings.Contains(m.errBar.text, errComposerDraft.Error()) {
				t.Fatalf("the prompt was held back for another reason: %q", m.errBar.text)
			}
		})
	}
}
