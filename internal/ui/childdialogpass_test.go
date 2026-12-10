package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// A child waiting on a question its parent could answer reads as one on the
// pass that captured its pane and on the passes that skip the unchanged pane,
// and stops reading as one when the question goes. The question is a recorded
// Claude AskUserQuestion with its colours, so the pass has to strip the
// capture before it can read the dialog.
func TestAChildsAnswerableDialogReadsTheSameOnSkippedPasses(t *testing.T) {
	m := buildModel(t)
	frame := readDialogFixture(t, "claude-2.1.284-w50-prose-single.ansi")
	tool := m.cfg.Tools["claude"]
	tool.Command = "sh -c " + tmux.ShellQuote("printf %s "+tmux.ShellQuote(frame)+
		"; read answer; printf '\\033[2J\\033[H❯ '; exec cat"+soleWriter)
	tool.Rules = []config.Rule{{State: status.Waiting,
		Pattern: `(?m)^[ \x{A0}]*Enter to select \x{B7} (?:[^\x{B7}\n]+\x{B7} )*Esc to cancel[ \x{A0}]*$`}}
	m.cfg.Tools["claude"] = tool
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	parent := seedSession(t, m.store, store.Session{ID: "parent01", Name: "lead", Tool: "claude"})
	id, err := m.spawnSessionAs("claude", "", "worker", t.TempDir(), "", "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range sessionPendingInputs(t, m, id) {
		if claimed, err := m.store.ClaimPendingInput(id, input); err != nil || !claimed {
			t.Fatalf("claim fixture launch input: %v", err)
		}
		if consumed, err := m.store.ConsumeClaimedPendingInput(id, input); err != nil || !consumed {
			t.Fatalf("consume fixture launch input: %v", err)
		}
	}
	if err := m.store.PlaceSession(id, "", parent.ID); err != nil {
		t.Fatal(err)
	}
	// tmux stamps a pane's last output in whole seconds, and a pane counts as
	// quiet, and so skippable, only once the capture starts in a later second.
	settle := func(marker string) {
		settledPane(t, m, id, marker)
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	}
	settle("Esc to cancel")
	m.poller.setInput(false, "")
	pass := func(force bool, captured int) bool {
		t.Helper()
		var stats passStat
		msg, ok := m.poller.refreshPass(&stats, force).(refreshMsg)
		if !ok {
			t.Fatal("pass failed")
		}
		if stats.captured != captured {
			t.Fatalf("pass captured %d panes, want %d", stats.captured, captured)
		}
		return msg.answerableWait[id]
	}
	// A pass that changes a row's status reads its pane again on the next
	// one, so each screen is captured twice before a pass can skip it.
	for _, force := range []bool{true, true, false} {
		captured := 0
		if force {
			captured = 1
		}
		if !pass(force, captured) {
			t.Fatalf("a pass (captured %d) did not read the child's question as one its parent could answer", captured)
		}
	}
	if err := m.tmux.SendKeys(id, "1", "Enter"); err != nil {
		t.Fatal(err)
	}
	settle("❯ ")
	for _, force := range []bool{true, true, false} {
		captured := 0
		if force {
			captured = 1
		}
		if pass(force, captured) {
			t.Fatalf("a pass (captured %d) still read a question that has gone", captured)
		}
	}
}
