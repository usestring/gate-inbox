package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
)

// Claude Code 2.1.358's add-directory prompt closes with "enter to confirm ·
// esc to exit" and lists unnumbered choices with "No, exit" first. A queued
// message's Enter would pick it, so the pass holds the message on the
// capture alone, before any key reaches the pane -- even on a pass that read
// the session as idle.
func TestInboxHoldsAMessageOnClaude358AddDirectoryPrompt(t *testing.T) {
	m := buildModel(t)
	// The shipped claude rules, not the test tool's own bare phrase.
	shipped, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	tool := m.cfg.Tools["claude-hooked"]
	tool.Rules = shipped.Tools["claude"].Rules
	m.cfg.Tools["claude-hooked"] = tool
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	sess := spawnedSession(t, m, "claude-hooked")
	queueMessage(t, m, sess.ID, "rebase on main")

	raw, err := os.ReadFile("../status/testdata/claude-2.1.358-add-directory.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	if _, ready := m.poller.engine.ActivityRegion(sess.Tool, pane); !ready {
		t.Fatal("fixture no longer reproduces the hazard: the region must read ready")
	}
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, err := m.store.QueuedCount(sess.ID); err != nil || queued != 1 {
		t.Fatalf("queued = %d (%v): a message was typed into the add-directory prompt", queued, err)
	}
	actual, err := m.tmux.CapturePane(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(actual, "rebase on main") {
		t.Fatalf("message reached a pane showing the add-directory prompt:\n%s", actual)
	}
}
