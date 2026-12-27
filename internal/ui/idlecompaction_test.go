package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Trimmed from a live pane, 2026-12-27: a finished turn, then the rows Claude
// Code draws under it when it compacts the conversation between turns.
const (
	answeredPane = "● The change is ready and its PR is open.\n\n" +
		"✻ Baked for 2m 1s · done 8:10 AM\n" + stoppedComposer
	compactingPane = "● The change is ready and its PR is open.\n\n" +
		"✻ Baked for 2m 1s · done 8:10 AM\n\n" +
		"✶ Compacting conversation… (14s)\n" + stoppedComposer
	compactedPane = "∷ Conversation compacted (ctrl+o to see the summary)\n\n" +
		"● The change is ready and its PR is open.\n\n" +
		"✻ Baked for 2m 1s · done 8:10 AM\n" +
		"  ⎿  Referenced file notes.md\n\n" +
		"∷ Compacted while idle, before the prompt cache expired · turn off with \"idleCompaction\": false in settings.json\n" +
		stoppedComposer
)

var newTurnPane = compactedPane[:len(compactedPane)-len(stoppedComposer)] +
	"\n❯ apply the review findings\n\n✽ Churning… (3s)\n" + stoppedComposer

// idleCompacted is a hooked Claude row at rest, whose hook log ends on
// the turn it finished; pass derives the row once from pane, the way a poll
// pass does, and keeps what it derived.
func idleCompacted(t *testing.T, id, rest string, acked bool) (m *Model, sess *store.Session, pass func(pane string) string) {
	t.Helper()
	m = buildModel(t)
	m.poller.engine = liveEngine(t)
	m.poller.statusSources = map[string]string{"claude": hooks.StatusSourceClaude}
	sess = &store.Session{ID: id, Tool: "claude", Cwd: "/work/repo", AgentSessionID: "conv-1", Status: rest, Acked: acked}
	claudeTranscript(t, *sess)
	appendHookLog(t, m, id, "working UserPromptSubmit\nworking PostToolUse\nfinished Stop\n")
	pass = func(pane string) string {
		t.Helper()
		got := deriveStatus(t, m, *sess, pane, true)
		sess.Status = got
		return got
	}
	if got := pass(answeredPane); got != rest {
		t.Fatalf("before the compaction: got %q, want %q", got, rest)
	}
	return m, sess, pass
}

// Live 2026-12-27: every row whose hook log ended on an idle compaction read
// idle and unacknowledged, a state no turn ever leaves, whether or not the
// operator had read the answer. An unread finish dropped out of finished, and
// a read one lost the fact it had been read. The compaction is not a turn:
// the row stays what it was, through the compaction and after it.
func TestAnIdleCompactionLeavesAnUnreadFinishFinished(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact1", status.Finished, false)

	appendHookLog(t, m, sess.ID, "working PreCompact\n")
	if got := pass(compactingPane); got != status.Finished {
		t.Fatalf("while compacting: got %q, want finished", got)
	}
	appendHookLog(t, m, sess.ID, "idle PostCompact\n")
	for i := range 2 {
		if got := pass(compactedPane); got != status.Finished {
			t.Fatalf("pass %d after the compaction: got %q, want finished", i, got)
		}
	}
}

// The poller only clears an acknowledgement on a pass that derives something
// other than a rest, so a read finish that never leaves idle stays read.
func TestAnIdleCompactionLeavesAReadFinishIdle(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact2", status.Idle, true)

	appendHookLog(t, m, sess.ID, "working PreCompact\n")
	if got := pass(compactingPane); got != status.Idle {
		t.Fatalf("while compacting: got %q, want idle", got)
	}
	appendHookLog(t, m, sess.ID, "idle PostCompact\n")
	if got := pass(compactedPane); got != status.Idle {
		t.Fatalf("after the compaction: got %q, want idle", got)
	}
}

// A compaction that starts and ends between two passes is not a missed turn.
func TestAnIdleCompactionBetweenTwoPassesIsNotATurn(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact3", status.Finished, false)

	appendHookLog(t, m, sess.ID, "working PreCompact\nidle PostCompact\n")
	if got := pass(compactedPane); got != status.Finished {
		t.Fatalf("got %q, want finished", got)
	}
}

// Claude Code can compact the same idle conversation more than once.
func TestRepeatedIdleCompactionsKeepTheFinish(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact4", status.Finished, false)

	appendHookLog(t, m, sess.ID, "working PreCompact\nidle PostCompact\n")
	pass(compactedPane)
	appendHookLog(t, m, sess.ID, "working PreCompact\n")
	if got := pass(compactingPane); got != status.Finished {
		t.Fatalf("second compaction: got %q, want finished", got)
	}
	appendHookLog(t, m, sess.ID, "idle PostCompact\n")
	if got := pass(compactedPane); got != status.Finished {
		t.Fatalf("after the second: got %q, want finished", got)
	}
}

// A turn after the compaction is a turn, whether or not a hook has reported it
// yet: a woken session can write prose before any hook fires.
func TestATurnAfterAnIdleCompactionStillReadsWorking(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact5", status.Finished, false)
	appendHookLog(t, m, sess.ID, "working PreCompact\nidle PostCompact\n")
	pass(compactedPane)

	if got := pass(newTurnPane); got != status.Working {
		t.Fatalf("a turn with no hook yet: got %q, want working", got)
	}
	appendHookLog(t, m, sess.ID, "working UserPromptSubmit\n")
	if got := pass(newTurnPane); got != status.Working {
		t.Fatalf("a turn its hook reported: got %q, want working", got)
	}
}

// A compaction in the middle of a turn follows a working line, and the turn
// it interrupted is still running.
func TestAMidTurnCompactionStillReadsWorking(t *testing.T) {
	m, sess, pass := idleCompacted(t, "compact6", status.Finished, false)
	appendHookLog(t, m, sess.ID, "working UserPromptSubmit\nworking PostToolUse\n")
	if got := pass(midTurnPane); got != status.Working {
		t.Fatalf("the turn: got %q, want working", got)
	}
	appendHookLog(t, m, sess.ID, "working PreCompact\n")
	if got := pass(compactingPane); got != status.Working {
		t.Fatalf("compacting mid-turn: got %q, want working", got)
	}
}

// Only a row at rest is held. A row the pane still reads as working through
// an idle compaction is left to the rules that settle it (backgroundstall.go,
// stoppedturn.go), rather than pinned on working here.
func TestAnIdleCompactionDoesNotHoldAWorkingRow(t *testing.T) {
	m, sess, _ := idleCompacted(t, "compact7", status.Finished, false)
	sess.Status = status.Working
	appendHookLog(t, m, sess.ID, "working PreCompact\nidle PostCompact\n")
	if _, held := m.poller.heldThroughCompaction(*sess, hooks.Event{State: status.Idle, Name: hooks.PostCompactEvent}, compactedPane, false); held {
		t.Fatal("a working row was held")
	}
}
