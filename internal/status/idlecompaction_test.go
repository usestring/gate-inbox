package status

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Live 2026-12-27, Claude Code 2.1.358, trimmed: a turn ended with a shell
// left running, and about an hour later Claude compacted the idle
// conversation and redrew the files it had read, the task still running and
// the restored skills under the turn-end summary. Read as a newer turn, they
// kept the tail from settling, and the row read working for hours.
const idleCompactionFixture = "testdata/claude-2.1.358-idle-compaction-shell.txt"

const idleCompactionTail = "✻ Cogitated for 22s · done 8:47 AM · 1 shell still running"

func readIdleCompaction(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(idleCompactionFixture)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	pane := string(raw)
	if !strings.Contains(pane, idleCompactionTail) {
		t.Fatal("fixture lost its turn-end tail")
	}
	return pane
}

func quietFor(age time.Duration) func() (time.Duration, bool) {
	return func() (time.Duration, bool) { return age, true }
}

// insertAboveComposer puts rows between the idle compaction notice and the
// composer, where a newer turn draws.
func insertAboveComposer(t *testing.T, pane string, rows ...string) string {
	t.Helper()
	marker := "\n" + strings.Repeat("─", 130) + "\n❯ "
	head, tail, ok := strings.Cut(pane, marker)
	if !ok {
		t.Fatal("fixture lost its composer")
	}
	return head + strings.Join(rows, "\n") + "\n" + marker + tail
}

func TestIdleCompactionUnderAShellTailReadsBackground(t *testing.T) {
	pane := readIdleCompaction(t)
	engine := defaultEngine(t)
	if got, _ := engine.Match("claude", pane); got != Working {
		t.Fatalf("Match = %q, want working while the tail stands", got)
	}
	rest, ok := engine.BackgroundRest("claude", pane)
	if !ok || rest != Finished {
		t.Fatalf("BackgroundRest = %q, %v; want finished, true", rest, ok)
	}
	if got, ok := SettleBackground(engine, "claude", pane, quietFor(time.Hour)); !ok || got != Background {
		t.Fatalf("SettleBackground after an hour = %q, %v; want background", got, ok)
	}
	if got, ok := SettleBackground(engine, "claude", pane, quietFor(BackgroundTailTrust)); !ok || got != Finished {
		t.Fatalf("SettleBackground past the trust = %q, %v; want finished", got, ok)
	}
}

// With nothing left running, the compacted turn is simply finished.
func TestIdleCompactionWithNothingRunningReadsFinished(t *testing.T) {
	pane := readIdleCompaction(t)
	pane = strings.Replace(pane, " · 1 shell still running", "", 1)
	engine := defaultEngine(t)
	if got, matched := engine.Match("claude", pane); got != Finished || !matched {
		t.Fatalf("Match = %q, %v; want finished, true", got, matched)
	}
	if _, ok := engine.BackgroundRest("claude", pane); ok {
		t.Fatal("BackgroundRest claimed a turn with nothing left running")
	}
}

// A turn the operator starts after the compaction is a newer turn.
func TestIdleCompactionThenANewTurnReadsWorking(t *testing.T) {
	pane := insertAboveComposer(t, readIdleCompaction(t),
		"",
		"❯ carry on",
		"",
		"● Checking the token again.",
		"",
		"✳ Frolicking… (3s · ↓ 120 tokens)",
	)
	engine := defaultEngine(t)
	if got, _ := engine.Match("claude", pane); got != Working {
		t.Fatalf("Match = %q, want working", got)
	}
	if got, ok := engine.BackgroundRest("claude", pane); ok {
		t.Fatalf("BackgroundRest = %q, true; a running turn is not a background tail", got)
	}
	finished := insertAboveComposer(t, readIdleCompaction(t),
		"",
		"❯ carry on",
		"",
		"● Done.",
		"",
		"✻ Worked for 4s",
	)
	if got, _ := engine.Match("claude", finished); got != Finished {
		t.Fatalf("Match after the newer turn ended = %q, want finished", got)
	}
}

// A compaction in the middle of a turn draws no idle notice; the rows under
// the old summary still read as a turn in progress, as they always have.
func TestMidTurnCompactionStillReadsWorking(t *testing.T) {
	pane := readIdleCompaction(t)
	head, _, _ := strings.Cut(pane, "∷ Compacted while idle")
	_, composer, _ := strings.Cut(pane, "settings.json\n")
	pane = head + "✳ Compacting conversation… (12s)\n" + composer
	engine := defaultEngine(t)
	if got, _ := engine.Match("claude", pane); got != Working {
		t.Fatalf("Match = %q, want working", got)
	}
	if got, ok := engine.BackgroundRest("claude", pane); ok {
		t.Fatalf("BackgroundRest = %q, true mid-turn", got)
	}
}

// A reply quoting the notice is indented under its bullet: it is the reply's
// prose, and the reply is still streaming.
func TestProseQuotingTheIdleNoticeStillReadsWorking(t *testing.T) {
	pane := readIdleCompaction(t)
	head, _, _ := strings.Cut(pane, "  ⎿  Referenced file\n")
	_, composer, _ := strings.Cut(pane, "settings.json\n")
	pane = head + strings.Join([]string{
		"",
		"❯ what did the stopped session show?",
		"",
		"● Its last rows were:",
		"",
		"  ∷ Compacted while idle, before the prompt cache expired",
		"",
		"✳ Frolicking… (3s)",
		"",
	}, "\n") + composer
	engine := defaultEngine(t)
	if got, _ := engine.Match("claude", pane); got != Working {
		t.Fatalf("Match = %q, want working", got)
	}
	if got, ok := engine.BackgroundRest("claude", pane); ok {
		t.Fatalf("BackgroundRest = %q, true while a reply streams", got)
	}
}

// A narrow pane wraps the tail and the notice onto indented rows of their own.
func TestIdleCompactionInANarrowPaneReadsBackground(t *testing.T) {
	pane := readIdleCompaction(t)
	pane = strings.Replace(pane, idleCompactionTail, "✻ Cogitated for 22s · done 8:47 AM · 1 shell still\n  running", 1)
	pane = strings.Replace(pane,
		"∷ Compacted while idle, before the prompt cache expired ·  turn off with \"idleCompaction\": false in settings.json",
		"∷ Compacted while idle, before the prompt cache\n  expired ·  turn off with \"idleCompaction\":\n  false in settings.json", 1)
	engine := defaultEngine(t)
	if got, _ := engine.Match("claude", pane); got != Working {
		t.Fatalf("Match = %q, want working while the tail stands", got)
	}
	rest, ok := engine.BackgroundRest("claude", pane)
	if !ok || rest != Finished {
		t.Fatalf("BackgroundRest = %q, %v; want finished, true", rest, ok)
	}
}
