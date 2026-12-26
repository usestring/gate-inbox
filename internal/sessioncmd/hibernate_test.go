package sessioncmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// restingRow is an idle agent with a live pane and no parent, so nothing
// tracks it: a send from the harness's caller proves the wake does not lean
// on a spawner's own restore.
func restingRow(t *testing.T, h *sessionHarness, id string) store.Session {
	t.Helper()
	return childRow(t, h, store.Session{ID: id, Name: "resting-" + id, Tool: "stoppable"}, true)
}

func hibernated(t *testing.T, h *sessionHarness) []string {
	t.Helper()
	ids, err := h.store.Hibernated()
	if err != nil {
		t.Fatalf("Hibernated: %v", err)
	}
	return ids
}

// The promise hibernate makes: mail sent while the agent is stopped is held,
// not dropped, and is still there, first in line, once a message from any
// sender has woken the agent on its conversation.
func TestHibernatedMailIsHeldAndWaitsForTheWokenAgent(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	rest := restingRow(t, h, "rest0001")

	result, err := h.sessions.Hibernate(h.caller.ID, rest.ID, false)
	if err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if len(result.Hibernated) != 1 || h.driver.Exists(rest.ID) {
		t.Fatalf("result = %+v, pane alive = %v; want the agent stopped", result, h.driver.Exists(rest.ID))
	}
	if !slices.Contains(hibernated(t, h), rest.ID) {
		t.Fatal("the row was not marked hibernated")
	}

	// A child's report reaches its parent's queue straight through the
	// store, and the board's poll then resolves the queue of every row it
	// finds dead. Both happen to a hibernated row.
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: rest.ID, SenderID: "kid00001", SenderName: "a-child", Body: "report: tests pass"}, store.DefaultInboxLimits); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	dropped, err := h.store.ResolveEndedRecipient(rest.ID, time.Now(), true)
	if err != nil || len(dropped) != 0 {
		t.Fatalf("the poll's resolve dropped %v (err %v) from a hibernated row", dropped, err)
	}

	sent, err := h.sessions.Send(h.caller.ID, rest.ID, "and one more thing", "", false)
	if err != nil {
		t.Fatalf("Send to a hibernated session from a sender that does not track it: %v", err)
	}
	if want := "woke hibernated session " + rest.ID; !strings.Contains(sent.Restored, want) {
		t.Fatalf("Restored = %q, want %q", sent.Restored, want)
	}
	if !h.driver.Exists(rest.ID) {
		t.Fatal("the send did not wake the agent")
	}
	if slices.Contains(hibernated(t, h), rest.ID) {
		t.Fatal("the woken row is still marked hibernated")
	}
	row, err := h.store.Get(rest.ID)
	if err != nil || row.Status == status.Dead {
		t.Fatalf("woken row = %+v err=%v; want it live so the poll types its mail in", row, err)
	}
	head, found, err := h.store.HeadMessage(rest.ID)
	if err != nil || !found || head.Body != "report: tests pass" {
		t.Fatalf("queue head = %+v found=%v err=%v; want the held report first", head, found, err)
	}
	if n, err := h.store.UndeliveredCount(rest.ID); err != nil || n != 2 {
		t.Fatalf("undelivered = %d err=%v; want the held report and the new message", n, err)
	}
}

// Mail that reaches a hibernated row without a send -- a child's question to
// its parent -- wakes it on the board's next pass.
func TestWakeHibernatedRelaunchesARowWithMailWaiting(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	rest := restingRow(t, h, "rest0002")
	quiet := restingRow(t, h, "rest0003")
	for _, id := range []string{rest.ID, quiet.ID} {
		if _, err := h.sessions.Hibernate(h.caller.ID, id, false); err != nil {
			t.Fatalf("Hibernate %s: %v", id, err)
		}
	}
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: rest.ID, SenderID: "kid00002", SenderName: "a-child", Body: "which branch?"}, store.DefaultInboxLimits); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	woken, err := h.sessions.WakeHibernated()
	if err != nil {
		t.Fatalf("WakeHibernated: %v", err)
	}
	if !slices.Equal(woken, []string{rest.ID}) {
		t.Fatalf("woken = %v, want only the row with mail", woken)
	}
	if !h.driver.Exists(rest.ID) || h.driver.Exists(quiet.ID) {
		t.Fatalf("panes: mail row alive=%v, quiet row alive=%v", h.driver.Exists(rest.ID), h.driver.Exists(quiet.ID))
	}
	if got := hibernated(t, h); !slices.Equal(got, []string{quiet.ID}) {
		t.Fatalf("hibernated = %v, want the quiet row alone", got)
	}
}

// Each thing a stop would lose holds the session running.
func TestHibernateRefusesASessionWithSomethingInFlight(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)

	working := restingRow(t, h, "busy0001")
	if err := h.store.UpdateStatus(working.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	waiting := childRow(t, h, store.Session{ID: "dlg00001", Name: "resting-dlg00001", Tool: "dialog", Status: status.Waiting}, false)
	if err := h.driver.Create(waiting.ID, waiting.Cwd, "printf 'Do you want to proceed?\\n  1. Yes\\n  2. No\\nEnter to confirm\\n\u276f ' && cat", nil, 80, 24); err != nil {
		t.Fatalf("create dialog pane: %v", err)
	}
	t.Cleanup(func() { _ = h.driver.Kill(waiting.ID) })
	mailed := restingRow(t, h, "mail0001")
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: mailed.ID, SenderID: "x0000001", SenderName: "x", Body: "hi"}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	parent := restingRow(t, h, "dad00001")
	childRow(t, h, store.Session{ID: "kid00003", Name: "busy-child", ParentID: parent.ID, Status: status.Working}, false)

	for _, tc := range []struct {
		id, want string
	}{
		{working.ID, "working, not idle or finished"},
		{waiting.ID, "is holding what only the operator can answer"},
		{mailed.ID, "1 message(s) are waiting"},
		{parent.ID, "child busy-child (id kid00003) is working"},
		{h.caller.ID, "cannot hibernate itself"},
	} {
		_, err := h.sessions.Hibernate(h.caller.ID, tc.id, false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Hibernate(%s) error = %v, want %q", tc.id, err, tc.want)
		}
		if tc.id != h.caller.ID && !h.driver.Exists(tc.id) {
			t.Errorf("refused hibernate of %s still stopped it", tc.id)
		}
	}
	if got := hibernated(t, h); len(got) != 0 {
		t.Fatalf("hibernated = %v after refusals", got)
	}
}

// A session-only timer lives in the agent's process, so a stop would cancel
// it: hibernate leaves the session up until the timer is gone. Not parallel:
// the transcript is found under HOME.
func TestHibernateRefusesASessionWithATimerArmed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := newSessionHarness(t)
	timed := childRow(t, h, store.Session{ID: "cron0001", Name: "resting-cron0001", Tool: "stoppable", AgentSessionID: "conv-timer"}, true)
	path, err := agentsession.ClaudeTranscriptPath(timed.Cwd, timed.AgentSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	armed := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c1","type":"tool_result","content":"Scheduled one-shot task 9650a388."}]},"toolUseResult":{"id":"9650a388","humanSchedule":"37 21 15 12 *","recurring":false,"durable":false,"nextFireAt":%d}}`,
		time.Now().Add(24*time.Hour).UnixMilli())
	if err := os.WriteFile(path, []byte(armed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = h.sessions.Hibernate(h.caller.ID, timed.ID, false)
	if err == nil || !strings.Contains(err.Error(), "session-only timers armed") || !strings.Contains(err.Error(), "9650a388") {
		t.Fatalf("Hibernate(timer armed) error = %v, want a refusal naming the timer", err)
	}
	if !h.driver.Exists(timed.ID) {
		t.Fatal("a refused hibernate still stopped the session")
	}
}

// A waiting session at a plain prompt is resting, not blocked: the question
// it asked lives in the transcript, which the relaunch on wake draws again, so
// stopping the process loses nothing the board cannot restore.
func TestHibernateStopsAWaitingSessionAtAPlainPrompt(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	asking := childRow(t, h, store.Session{ID: "wait0001", Name: "waiting-at-prompt", Tool: "resting", Status: status.Waiting}, false)
	if err := h.driver.Create(asking.ID, asking.Cwd, "printf '\u276f ' && cat", nil, 80, 24); err != nil {
		t.Fatalf("create resting pane: %v", err)
	}
	t.Cleanup(func() { _ = h.driver.Kill(asking.ID) })

	if _, err := h.sessions.Hibernate(h.caller.ID, asking.ID, false); err != nil {
		t.Fatalf("Hibernate(waiting at a plain prompt) = %v, want it stopped", err)
	}
	if h.driver.Exists(asking.ID) {
		t.Fatal("a waiting session at a plain prompt was refused")
	}
	if got := hibernated(t, h); !slices.Equal(got, []string{asking.ID}) {
		t.Fatalf("hibernated = %v, want the waiting row", got)
	}
}

// A word or two left at the prompt is a stray keystroke or an instruction
// still being thought about, and costs less to retype than an agent costs to
// keep resident, so it goes with the process. Past that it is somebody's
// writing and holds the session up.
func TestHibernateWeighsTheDraftLeftAtThePrompt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		hibernates bool
	}{
		{"one word", "\u276f fix ", true},
		{"two words", "\u276f fix the ", true},
		{"a real draft", "\u276f please refactor the whole module first ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSessionHarness(t)
			asking := childRow(t, h, store.Session{ID: "draft001", Name: "waiting-with-draft", Tool: "resting", Status: status.Waiting}, false)
			if err := h.driver.Create(asking.ID, asking.Cwd, "printf '"+tc.line+"' && sleep 60", nil, 80, 24); err != nil {
				t.Fatalf("create pane: %v", err)
			}
			t.Cleanup(func() { _ = h.driver.Kill(asking.ID) })

			_, err := h.sessions.Hibernate(h.caller.ID, asking.ID, false)
			if tc.hibernates {
				if err != nil {
					t.Fatalf("Hibernate(%s) = %v, want it stopped", tc.name, err)
				}
				if h.driver.Exists(asking.ID) {
					t.Fatal("a short draft held the session up")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "is holding what only the operator can answer") {
				t.Fatalf("Hibernate(%s) error = %v, want the draft to hold it", tc.name, err)
			}
			if !h.driver.Exists(asking.ID) {
				t.Fatal("refused hibernate still stopped it")
			}
		})
	}
}

// The sweep takes only sessions rested past the window, and a dry run
// stops nothing.
func TestHibernateIdleTakesOnlySessionsRestedPastTheWindow(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	old := restingRow(t, h, "old00001")
	fresh := restingRow(t, h, "new00001")
	// A status move is stamped with the pass's time, which is how a row
	// comes to have rested a given while.
	if err := h.store.ApplyDerivedStates(time.Now().Add(-4*time.Hour), []store.DerivedState{{ID: old.ID, Status: status.Finished}}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.ApplyDerivedStates(time.Now(), []store.DerivedState{{ID: fresh.ID, Status: status.Finished}}); err != nil {
		t.Fatal(err)
	}

	plan, err := h.sessions.HibernateIdle(3*time.Hour, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !h.driver.Exists(old.ID) || len(hibernated(t, h)) != 0 {
		t.Fatal("the dry run stopped something")
	}
	var planned []string
	for _, sess := range plan.Hibernated {
		planned = append(planned, sess.ID)
	}
	if !slices.Contains(planned, old.ID) || slices.Contains(planned, fresh.ID) {
		t.Fatalf("plan = %v, want the rested row and not the fresh one", planned)
	}

	if _, err := h.sessions.HibernateIdle(3*time.Hour, false); err != nil {
		t.Fatalf("HibernateIdle: %v", err)
	}
	if h.driver.Exists(old.ID) || !h.driver.Exists(fresh.ID) {
		t.Fatalf("old alive=%v fresh alive=%v", h.driver.Exists(old.ID), h.driver.Exists(fresh.ID))
	}
	if row, err := h.store.Get(old.ID); err != nil || row.Archived {
		t.Fatalf("hibernated row = %+v err=%v; it must stay on the active list", row, err)
	}
}

// A row that can no longer come back -- its worktree was removed while it
// slept -- must not hold its mail forever: it leaves the set and its queue is
// resolved as an ended session's, so the sender hears what went.
func TestWakeHibernatedGivesUpOnARowThatCannotComeBack(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	dir := filepath.Join(t.TempDir(), "worktree")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := childRow(t, h, store.Session{ID: "gone0001", Name: "resting-gone", Tool: "stoppable", Cwd: dir}, true)
	if _, err := h.sessions.Hibernate(h.caller.ID, gone.ID, false); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: gone.ID, SenderID: h.caller.ID, SenderName: h.caller.Name, Body: "still there?"}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}

	woken, err := h.sessions.WakeHibernated()
	if err == nil || len(woken) != 0 {
		t.Fatalf("woken = %v err = %v; want a failure naming the row", woken, err)
	}
	if slices.Contains(hibernated(t, h), gone.ID) {
		t.Fatal("a row that cannot be woken is still hibernated and would be retried every pass")
	}
	if n, err := h.store.UndeliveredCount(gone.ID); err != nil || n != 0 {
		t.Fatalf("undelivered = %d err=%v; want the queue resolved", n, err)
	}
}

// A hibernated session is resting, not over, and the tools say so: a caller
// told it was dead would revive it by hand or give up on the work it holds.
// A row that really died stays dead beside it.
func TestListReportsAHibernatedSessionAsHibernatingNotDead(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	rest := restingRow(t, h, "rest0010")
	gone := childRow(t, h, store.Session{ID: "gone0010", Name: "gone", Status: status.Dead}, false)
	if _, err := h.sessions.Hibernate(h.caller.ID, rest.ID, false); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}

	list, err := h.sessions.List(h.caller.ID, ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := map[string]string{}
	for _, sess := range list.Sessions {
		got[sess.ID] = sess.Status
	}
	if got[rest.ID] != status.Hibernating || got[gone.ID] != status.Dead {
		t.Fatalf("statuses = %v; want %s hibernating and %s dead", got, rest.ID, gone.ID)
	}

	only, err := h.sessions.List(h.caller.ID, ListOptions{Status: []string{status.Hibernating}})
	if err != nil {
		t.Fatalf("List hibernating: %v", err)
	}
	if len(only.Sessions) != 1 || only.Sessions[0].ID != rest.ID {
		t.Fatalf("hibernating filter = %+v, want only %s", only.Sessions, rest.ID)
	}
	dead, err := h.sessions.List(h.caller.ID, ListOptions{Status: []string{status.Dead}})
	if err != nil {
		t.Fatalf("List dead: %v", err)
	}
	for _, sess := range dead.Sessions {
		if sess.ID == rest.ID {
			t.Fatal("the dead filter listed a hibernated session")
		}
	}
}

// send_children is a message to every child, and a hibernated child is
// resting until one comes: it wakes on its conversation and the message is
// queued once, to go in when it is at its prompt, instead of being skipped
// as dead.
func TestSendChildrenWakesAHibernatedChildAndQueuesTheMessageOnce(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	kid := childRow(t, h, store.Session{ID: "kid00010", Name: "sleepy-kid", Tool: "stoppable", ParentID: h.caller.ID}, true)
	if _, err := h.sessions.Hibernate(h.caller.ID, kid.ID, false); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}

	sent, err := h.sessions.SendChildren(h.caller.ID, "the branch moved")
	if err != nil {
		t.Fatalf("SendChildren: %v", err)
	}
	if sent.Queued != 1 || sent.Skipped != 0 {
		t.Fatalf("sent = %+v, want the hibernated child sent to", sent)
	}
	if !h.driver.Exists(kid.ID) {
		t.Fatal("send_children did not wake the hibernated child")
	}
	if slices.Contains(hibernated(t, h), kid.ID) {
		t.Fatal("the woken child is still marked hibernated")
	}
	if n, err := h.store.UndeliveredCount(kid.ID); err != nil || n != 1 {
		t.Fatalf("queued for the child = %d (err %v), want the message once", n, err)
	}
}

// A hibernated session stopped only once it was at rest, so a wait on it
// has its answer: it reached a resting state rather than died.
func TestObserveWaitCountsAHibernatedSessionAsRestingNotDied(t *testing.T) {
	t.Parallel()
	current := []store.Session{{ID: "rest0011", Status: status.Hibernating}, {ID: "gone0011", Status: status.Dead}}
	wanted := map[string]bool{}
	for _, state := range restingStates {
		wanted[state] = true
	}
	seen, outcome, settled, err := observeWait(current, map[string]bool{}, wanted, func(store.Session) (bool, error) { return false, nil })
	if err != nil {
		t.Fatalf("observeWait: %v", err)
	}
	if outcome != WaitReached || settled != 2 {
		t.Fatalf("outcome = %s, settled = %d; want reached with both settled", outcome, settled)
	}
	if seen[0].state != status.Hibernating || seen[0].outcome != WaitReached {
		t.Fatalf("hibernated observation = %+v, want hibernating and reached", seen[0])
	}

	delete(wanted, status.Hibernating)
	delete(wanted, status.Dead)
	seen, _, _, err = observeWait(current, map[string]bool{}, wanted, func(store.Session) (bool, error) { return false, nil })
	if err != nil {
		t.Fatalf("observeWait: %v", err)
	}
	if seen[0].outcome == WaitDied || seen[1].outcome != WaitDied {
		t.Fatalf("outcomes = %s, %s; a hibernated session never reads as a death, a dead one does", seen[0].outcome, seen[1].outcome)
	}
}

// A hibernated session on a provider wakes on that provider and model, with
// the provider's endpoint in the session's own settings, rather than on the
// own login.
func TestWakeHibernatedKeepsTheProviderAndModel(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	source, _ := claudeSource(t, h)
	if err := h.store.SetLaunchTarget(source.ID, "glm-claude", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Create(source.ID, source.Cwd, "sleep 60", nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.driver.Kill(source.ID) })
	if _, err := h.sessions.Hibernate(h.caller.ID, source.ID, false); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if !slices.Contains(hibernated(t, h), source.ID) {
		t.Fatal("the row was not marked hibernated")
	}
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: source.ID, SenderID: "kid00009", SenderName: "a-child", Body: "which branch?"}, store.DefaultInboxLimits); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	woken, err := h.sessions.WakeHibernated()
	if err != nil || !slices.Equal(woken, []string{source.ID}) {
		t.Fatalf("WakeHibernated = %v, %v; want the provider row woken", woken, err)
	}
	if row, err := h.store.Get(source.ID); err != nil || row.Provider != "glm-claude" || row.Model != "glm-5" || row.Account != "" {
		t.Fatalf("woken row = provider %q model %q account %q, %v; want glm-claude and glm-5", row.Provider, row.Model, row.Account, err)
	}
	env := sessionSettingsEnv(t, h, source.ID)
	if env["ANTHROPIC_BASE_URL"] != "https://glm.example" {
		t.Fatalf("woken session settings env = %v; want the provider's endpoint", env)
	}
}
