package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

const (
	judgeStarted  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_judge","type":"tool_result","content":"Command running in background with ID: bjudge1."}]},"toolUseResult":{"stdout":"","backgroundTaskId":"bjudge1"}}`
	judgeNotified = `{"type":"queue-operation","operation":"enqueue","content":"<task-notification>\n<task-id>bjudge1</task-id>\n<status>completed</status>\n</task-notification>"}`
)

// claudeTranscript points HOME at a scratch directory and returns where
// Claude Code would keep sess's transcript under it.
func claudeTranscript(t *testing.T, sess store.Session) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	path, err := agentsession.ClaudeTranscriptPath(sess.Cwd, sess.AgentSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, line := range lines {
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

// The 2026-10-02 loss, replayed: a child ends its turn with two judge runs
// going in the background, the board tells its spawner it finished, the
// spawner reads that and leaves it alone past the grace -- and the sweep
// ended the agent and the runs with it. A transcript still naming a task
// that has not ended holds the child; the notice that the task ended frees
// it to go as before.
func TestTheChildSweepHoldsAFinishedChildWithBackgroundWorkRunning(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	if err := m.store.SetAgentSessionID(kid.ID, "conv-judges"); err != nil {
		t.Fatalf("SetAgentSessionID: %v", err)
	}
	loadStoredRows(t, m)
	kid, _ = m.sessionByID(kid.ID)
	transcript := claudeTranscript(t, kid)
	appendTranscript(t, transcript, judgeStarted)
	relayRest(t, m, parent, kid, true)

	runChildSweep(t, m)
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived || !m.tmux.Exists(kid.ID) {
		t.Fatalf("the sweep ended a child whose background shell was still running: %+v, %v", row, err)
	}

	appendTranscript(t, transcript, judgeNotified)
	loadStoredRows(t, m)
	runChildSweep(t, m)
	row, err := m.store.Get(kid.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !row.Archived || m.tmux.Exists(kid.ID) {
		t.Fatalf("the sweep kept a finished child after its background work ended: %+v", row)
	}
}

// The 2026-12-14 loss, replayed: a finished child holding a session-only
// one-shot check was archived before it fired, which cancelled the check its
// spawner relied on. An armed timer holds the child; its cancellation frees
// it to go as before.
func TestTheChildSweepHoldsAFinishedChildWithATimerArmed(t *testing.T) {
	armed := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c1","type":"tool_result","content":"Scheduled one-shot task 9650a388."}]},"toolUseResult":{"id":"9650a388","humanSchedule":"37 21 15 12 *","recurring":false,"durable":false,"nextFireAt":%d}}`, time.Now().Add(24*time.Hour).UnixMilli())
	const (
		delCalled = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_del","name":"CronDelete","input":{"id":"9650a388"}}]}}`
		cancelled = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_del","type":"tool_result","content":"Cancelled job 9650a388."}]},"toolUseResult":{"id":"9650a388"}}`
	)
	m, parent, kid := finishedFanOut(t)
	if err := m.store.SetAgentSessionID(kid.ID, "conv-timer"); err != nil {
		t.Fatalf("SetAgentSessionID: %v", err)
	}
	loadStoredRows(t, m)
	kid, _ = m.sessionByID(kid.ID)
	transcript := claudeTranscript(t, kid)
	appendTranscript(t, transcript, armed)
	relayRest(t, m, parent, kid, true)

	runChildSweep(t, m)
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived || !m.tmux.Exists(kid.ID) {
		t.Fatalf("the sweep ended a child whose timer was still armed: %+v, %v", row, err)
	}

	appendTranscript(t, transcript, delCalled, cancelled)
	loadStoredRows(t, m)
	runChildSweep(t, m)
	row, err := m.store.Get(kid.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !row.Archived || m.tmux.Exists(kid.ID) {
		t.Fatalf("the sweep kept a finished child after its timer was cancelled: %+v", row)
	}
}

// A hold is news when it starts, not on every pass it lasts. A finished child
// with a shell left running was held, and said so at info, on every sweep:
// 2,147 identical lines for one child in an afternoon. The hold is logged at
// info once, at debug while it stands, and at info again only once it has
// lifted and come back.
func TestAChildHeldForItsBackgroundWorkIsLoggedOnceNotEveryPass(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	if err := m.store.SetAgentSessionID(kid.ID, "conv-judges"); err != nil {
		t.Fatalf("SetAgentSessionID: %v", err)
	}
	m.cfg.Children.KeepFinished = false
	loadStoredRows(t, m)
	kid, _ = m.sessionByID(kid.ID)
	transcript := claudeTranscript(t, kid)
	appendTranscript(t, transcript, judgeStarted)
	relayRest(t, m, parent, kid, true)
	path := logToTemp(t)

	for range 3 {
		runChildSweep(t, m)
	}
	const line = "child sweep held a finished child whose background work is still running"
	if got := strings.Count(readLog(t, path), line); got != 1 {
		t.Fatalf("three sweeps over one hold logged it %d times at info, want once", got)
	}
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived {
		t.Fatalf("the hold itself stopped holding: %+v, %v", row, err)
	}
}

// The status the spawner is told follows the transcript too: Stop fired, but
// a task still pending keeps the row off finished, however the pane is drawn.
func TestHookFinishedReadsBackgroundWhileTheTranscriptNamesAPendingTask(t *testing.T) {
	m := buildModel(t)
	sess := store.Session{ID: "hooked-bg", Tool: "claude-hooked", Cwd: t.TempDir(), AgentSessionID: "conv-bg"}
	transcript := claudeTranscript(t, sess)
	appendTranscript(t, transcript, judgeStarted)
	writeHookStatus(t, m, sess.ID, status.Finished)

	pane := "⏺ The judges are still running.\n✻ Worked for 3s\n❯ \n"
	if got := deriveStatus(t, m, sess, pane, true); got != status.Background {
		t.Fatalf("a pending background task should read background, got %q", got)
	}
	sess.Acked = true
	if got := deriveStatus(t, m, sess, pane, true); got != status.Background {
		t.Fatalf("an acked session with a pending background task should still read background, got %q", got)
	}

	appendTranscript(t, transcript, judgeNotified)
	sess.Acked = false
	if got := deriveStatus(t, m, sess, pane, true); got != status.Finished {
		t.Fatalf("once the task ended the hook's finish should stand, got %q", got)
	}
}

// The pane fallback: a summary Claude wrapped in a narrow pane still names
// the shells left running, so Stop's finish is upgraded to working.
func TestHookFinishedUpgradesToWorkingOnAWrappedShellsTail(t *testing.T) {
	m := buildModel(t)
	sess := store.Session{ID: "hooked-wrap", Tool: "claude-hooked"}
	writeHookStatus(t, m, sess.ID, status.Finished)

	pane := "⏺ The judges are still running; the final report\n  goes out once they finish.\n\n✻ Sautéed for 8m 35s · done 0:41 · 2 shells still \n  running\n\n❯ \n"
	if got := deriveStatus(t, m, sess, pane, true); got != status.Working {
		t.Fatalf("a wrapped still-running tail should upgrade hook finished to working, got %q", got)
	}
}

// The process tree is the last word: a Bash tool shell still up under the
// agent holds it whatever the transcript and the pane say.
func TestChildBackgroundWorkCountsBashToolShellsUnderThePane(t *testing.T) {
	shell := exec.Command("sh", "-c", "sleep 30; : /opt/agent/shell-snapshots/snapshot-zsh-1.sh")
	shell.Env = tmuxtest.Environ()
	if err := shell.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = shell.Process.Kill()
		_ = shell.Wait()
	})
	self := func(string) (int, error) { return os.Getpid(), nil }
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, shells := childBackgroundWork(nil, store.Session{ID: "kid"}, self, agentsession.NewProcs())
		if shells == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shells = %d, want the one marked shell under this process", shells)
		}
		time.Sleep(50 * time.Millisecond)
	}

	_ = shell.Process.Kill()
	_ = shell.Wait()
	if _, shells := childBackgroundWork(nil, store.Session{ID: "kid"}, self, agentsession.NewProcs()); shells != 0 {
		t.Fatalf("shells = %d after the shell exited", shells)
	}
}

// A terminal running a command is held; one back at its prompt is not.
func TestTerminalBusyCountsCommandsUnderTheShell(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.Env = tmuxtest.Environ()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	self := func(string) (int, error) { return os.Getpid(), nil }
	if got := terminalBusy("term", self, agentsession.NewProcs()); got < 1 {
		t.Fatalf("terminalBusy = %d with a command running under the shell", got)
	}
	idle := func(string) (int, error) { return cmd.Process.Pid, nil }
	if got := terminalBusy("term", idle, agentsession.NewProcs()); got != 0 {
		t.Fatalf("terminalBusy = %d for a process with no children", got)
	}
}

// A parent whose queue stays full refuses the relayed dialog on every pass.
// The first refusal is news at info; the same refusal again is not, and the
// line comes back once the send goes through and is refused anew.
func TestARepeatedChildDialogRefusalIsLoggedOnceNotEveryPass(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	for i := range store.DefaultInboxLimits.QueueCap {
		_, _, err := m.store.Enqueue(store.InboxMessage{
			SessionID: parent.ID, SenderID: fmt.Sprintf("sender-%d", i), SenderName: "sender",
			Body: fmt.Sprintf("filler %d", i), Fingerprint: fmt.Sprintf("filler-%d", i), SentAt: time.Now(),
		}, store.DefaultInboxLimits)
		if err != nil {
			t.Fatalf("filling the parent's queue (%d): %v", i, err)
		}
	}
	path := logToTemp(t)
	relay := &childDialogRelay{}
	for range 3 {
		if err := m.poller.sendChildDialog(kid, parent, relay, "which branch?", false, time.Now()); err != nil {
			t.Fatalf("sendChildDialog: %v", err)
		}
	}
	const line = "child dialog not relayed to its parent yet"
	if got := strings.Count(readLog(t, path), line); got != 1 {
		t.Fatalf("three refusals for one reason logged %d times at info, want once", got)
	}
	if relay.refusal == "" {
		t.Fatal("the relay forgot why it was refused")
	}
}
