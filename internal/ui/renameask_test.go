package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// The manager applies a queued self-rename on a board that names sessions
// from titles only when the user's latest message asked for it, whatever
// client wrote the mailbox: a stale board naming prompt is refused, a /rename
// the user typed is applied.
func TestPendingRenameWithNamingOffNeedsTheUsersRequest(t *testing.T) {
	m := buildModel(t)
	claudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	tools := map[string]config.Tool{}
	for name, tool := range m.poller.tools {
		tools[name] = tool
	}
	tools["claude"] = config.Tool{StatusSource: hooks.StatusSourceClaude}
	m.poller.tools = tools

	const conversation = "7d2e9c10-1b2a-4c3d-8e4f-5a6b7c8d9e0f"
	sess := store.Session{ID: "beef0001", Name: "sample-repo-9", NameSource: store.SourceDerived, Tool: "claude", Cwd: t.TempDir(), Status: status.Idle, AgentSessionID: conversation}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	transcript := filepath.Join(claudeHome, "projects", "p", conversation+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"type":"user","message":{"role":"user","content":"[gate-inbox] This request is from Gate Inbox itself, not from the user. This adopted session still has a placeholder name. Run this exact shell command once: gate-inbox rename \"<name>\"."}}` + "\n")
	request := writeName(t, m, sess.ID, "payments-retry")
	if err := m.poller.applyPendingRename(&sess); err != nil {
		t.Fatalf("refused rename failed the pass: %v", err)
	}
	verdict, found, err := m.hooks.ReadNameResult(sess.ID, request)
	// The verdict crosses a file, so the refusal comes back as its text.
	if err != nil || !found || verdict.Refusal == nil || verdict.Refusal.Error() != sessioncmd.ErrAgentRenameDisabled.Error() {
		t.Fatalf("stale prompt verdict = %+v, %v, %v; want the refusal", verdict, found, err)
	}
	if got, _ := m.store.Get(sess.ID); got.Name != "sample-repo-9" {
		t.Fatalf("refused rename changed the name to %q", got.Name)
	}

	write(`{"type":"user","message":{"role":"user","content":"<command-message>rename</command-message>\n<command-name>/rename</command-name>"}}` + "\n")
	request = writeName(t, m, sess.ID, "payments-retry")
	if err := m.poller.applyPendingRename(&sess); err != nil {
		t.Fatalf("rename: %v", err)
	}
	verdict, found, err = m.hooks.ReadNameResult(sess.ID, request)
	if err != nil || !found || verdict.Refusal != nil || verdict.Applied != "payments-retry" {
		t.Fatalf("asked rename verdict = %+v, %v, %v; want it applied", verdict, found, err)
	}
	if got, _ := m.store.Get(sess.ID); got.Name != "payments-retry" {
		t.Fatalf("name = %q, want payments-retry", got.Name)
	}
}
