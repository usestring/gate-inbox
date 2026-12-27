package ui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	watchStarted  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_w","type":"tool_result","content":"x"}]},"toolUseResult":{"stdout":"","backgroundTaskId":"bwatch1"}}`
	watchStopped  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_s","type":"tool_result","content":"x"}]},"toolUseResult":{"message":"Successfully stopped task: bwatch1 (sleep 2)","task_id":"bwatch1","task_type":"local_bash"}}`
	watch2Started = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_w2","type":"tool_result","content":"x"}]},"toolUseResult":{"stdout":"","backgroundTaskId":"bwatch2"}}`
	watch2Ended   = `{"type":"queue-operation","operation":"enqueue","content":"<task-notification>\n<task-id>bwatch2</task-id>\n<status>completed</status>\n</task-notification>"}`
	agentLaunched = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_a","type":"tool_result","content":"x"}]},"toolUseResult":{"isAsync":true,"agentId":"a1234567890abcdef"}}`

	stoppedComposer = "\n────────────────────\n❯ \n────────────────────\n  ⏵⏵ auto mode on\n"

	tailedPane   = "● Merge #85 first.\n\n✻ Churned for 6m 28s · done 2:04 AM · 1 shell still running\n" + stoppedComposer
	untailedPane = "● Merge #85 first.\n\n✻ Churned for 6m 28s · done 2:04 AM\n" + stoppedComposer
	midTurnPane  = "● Merge #85 first.\n\n✽ Churning… (6m 28s · ↓ 9.1k tokens)\n" + stoppedComposer
)

// stoppedTurn is a hooked Claude session whose conversation holds lines, with
// the newest hook event at hook. read is what one poll pass makes of a pane.
func stoppedTurn(t *testing.T, id, hook string, lines ...string) (m *Model, sess *store.Session, transcript string, read func(string) string) {
	t.Helper()
	m = buildModel(t)
	m.poller.engine = liveEngine(t)
	m.poller.statusSources = map[string]string{"claude": hooks.StatusSourceClaude}
	sess = &store.Session{ID: id, Tool: "claude", Cwd: "/work/repo", AgentSessionID: "conv-1", Status: status.Working}
	transcript = claudeTranscript(t, *sess)
	appendTranscript(t, transcript, lines...)
	writeHookStatus(t, m, id, hook)
	read = func(pane string) string {
		t.Helper()
		hashes := map[string]uint64{}
		derived, err := m.poller.derivePaneStatus(*sess, pane, true, hashes)
		if err != nil {
			t.Fatal(err)
		}
		m.poller.paneHashes = hashes
		sess.Status = m.poller.settleBackground(*sess, pane, derived, time.Now())
		return sess.Status
	}
	return m, sess, transcript, read
}

func noScreenGrace(t *testing.T) {
	t.Helper()
	prev := stoppedScreenGrace
	stoppedScreenGrace = 0
	t.Cleanup(func() { stoppedScreenGrace = prev })
}

// Live 2026-12-27: a turn stopped one background shell with TaskStop, left a
// second running and ended at 02:04:24. The row read working until the
// operator opened the session at 02:16 and its screen was redrawn.
func TestAStoppedTurnWithAShellRunningReadsBackgroundWhateverThePaneSays(t *testing.T) {
	_, _, _, read := stoppedTurn(t, "stopped1", status.Finished, watchStarted, watchStopped, watch2Started)
	for name, pane := range map[string]string{"tail drawn": tailedPane, "tail missing": untailedPane} {
		if got := read(pane); got != status.Background {
			t.Errorf("%s: got %q, want background", name, got)
		}
	}
}

func TestAStoppedTurnWhoseOnlyTaskWasStoppedReadsFinished(t *testing.T) {
	_, sess, _, read := stoppedTurn(t, "stopped2", status.Finished, watchStarted, watchStopped)
	if got := read(untailedPane); got != status.Finished {
		t.Fatalf("got %q, want finished", got)
	}
	sess.Acked = true
	if got := read(untailedPane); got != status.Idle {
		t.Fatalf("acknowledged: got %q, want idle", got)
	}
}

func TestABackgroundTaskEndingWakesTheSessionAndSettlesAgain(t *testing.T) {
	m, sess, transcript, read := stoppedTurn(t, "stopped3", status.Finished, watch2Started)
	if got := read(untailedPane); got != status.Background {
		t.Fatalf("shell running: got %q, want background", got)
	}
	appendTranscript(t, transcript, watch2Ended)
	writeHookStatus(t, m, sess.ID, status.Working)
	if got := read(midTurnPane); got != status.Working {
		t.Fatalf("woken: got %q, want working", got)
	}
	writeHookStatus(t, m, sess.ID, status.Finished)
	if got := read(untailedPane); got != status.Finished {
		t.Fatalf("second turn over: got %q, want finished", got)
	}
}

func TestANormalTurnEndReadsFinished(t *testing.T) {
	_, _, _, read := stoppedTurn(t, "stopped4", status.Finished, `{"type":"assistant"}`)
	if got := read(untailedPane); got != status.Finished {
		t.Fatalf("got %q, want finished", got)
	}
}

func TestAMidTurnSessionWithAShellRunningStaysWorking(t *testing.T) {
	noScreenGrace(t)
	_, _, _, read := stoppedTurn(t, "stopped5", status.Working, watch2Started)
	for range 3 {
		if got := read(midTurnPane); got != status.Working {
			t.Fatalf("got %q, want working", got)
		}
	}
}

// Agents spend tokens after the turn that launched them ends, so they hold
// the row working whether the transcript or the pane names them.
func TestAStoppedTurnWithAgentsRunningStaysWorking(t *testing.T) {
	noScreenGrace(t)
	wait := strings.Replace(untailedPane, "✻ Churned for 6m 28s · done 2:04 AM", "✻ Waiting for 2 background agents to finish", 1)
	for _, tc := range []struct {
		name, pane string
		lines      []string
	}{
		{"transcript", untailedPane, []string{watch2Started, agentLaunched}},
		{"pane", wait, []string{watch2Started}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, read := stoppedTurn(t, "agents-"+tc.name, status.Finished, tc.lines...)
			for range 3 {
				if got := read(tc.pane); got != status.Working {
					t.Fatalf("got %q, want working", got)
				}
			}
		})
	}
}

// Live 2026-12-27: a row read working for twelve hours because Claude had
// compacted its idle conversation and listed the files it kept under the
// summary, so the shell tail was no longer the last thing on the pane.
func TestATailWithOutputUnderItReadsBackground(t *testing.T) {
	noScreenGrace(t)
	raw, err := os.ReadFile("testdata/claude-tail-under-compaction.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{status.Idle, status.Finished} {
		_, _, _, read := stoppedTurn(t, "compact-"+hook, hook, watch2Started)
		read(string(raw))
		if got := read(string(raw)); got != status.Background {
			t.Errorf("hook %s: got %q, want background", hook, got)
		}
	}
}

// A running spinner counts seconds, so one that stands still under a Stop is
// a frame nobody redrew. One that moves is a turn whose hook was missed.
func TestASpinnerUnderAStoppedTurnCountsOnlyWhileItMoves(t *testing.T) {
	noScreenGrace(t)
	_, _, _, read := stoppedTurn(t, "stopped8", status.Finished, watch2Started)
	for _, elapsed := range []string{"6m 28s", "6m 29s", "6m 30s"} {
		if got := read(strings.Replace(midTurnPane, "6m 28s", elapsed, 1)); got != status.Working {
			t.Fatalf("moving at %s: got %q, want working", elapsed, got)
		}
	}
	read(midTurnPane)
	if got := read(midTurnPane); got != status.Background {
		t.Fatalf("frozen: got %q, want background", got)
	}
}

func TestAFrozenScreenIsGivenItsGrace(t *testing.T) {
	_, _, _, read := stoppedTurn(t, "stopped9", status.Finished, watch2Started)
	for range 3 {
		if got := read(midTurnPane); got != status.Working {
			t.Fatalf("inside the grace: got %q, want working", got)
		}
	}
}

// A shell nothing will ever end stops counting once the conversation has
// been quiet for status.BackgroundTailTrust, drawn on the pane or not.
func TestAShellOnlyTheTranscriptNamesIsNotBelievedForever(t *testing.T) {
	_, _, transcript, read := stoppedTurn(t, "stopped10", status.Finished, watch2Started)
	old := time.Now().Add(-status.BackgroundTailTrust - time.Hour)
	if err := os.Chtimes(transcript, old, old); err != nil {
		t.Fatal(err)
	}
	if got := read(untailedPane); got != status.Finished {
		t.Fatalf("got %q, want finished", got)
	}
}
