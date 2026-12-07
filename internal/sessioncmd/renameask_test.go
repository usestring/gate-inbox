package sessioncmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// With [naming] ask off, the default, the board names sessions from their
// titles and refuses a rename the agent starts on its own -- including one
// answering a naming prompt the board typed into the pane before that
// default changed. A rename the user asked for with /rename goes through:
// the user's own latest message in the transcript is the proof.
func TestRenameWithNamingOffTakesOnlyARenameTheUserAsked(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)
	claudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	cwd := t.TempDir()

	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	const id, conversation = "cafe0002", "0f3c2a51-6d1e-4c55-9a1b-2b7c3d4e5f60"
	if err := st.CreateSession(store.Session{ID: id, Name: "sample-repo-9", Tool: "claude", Cwd: cwd, Status: status.Idle, AgentSessionID: conversation}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	st.Close()

	transcript := filepath.Join(claudeHome, "projects", "conversations", conversation+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(lines ...string) {
		t.Helper()
		var body []byte
		for _, line := range lines {
			body = append(body, line+"\n"...)
		}
		if err := os.WriteFile(transcript, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if convo.TranscriptFor(claudeHome, conversation, cwd) != transcript {
			t.Fatal("the transcript is not where the rename looks for it")
		}
	}
	const (
		task        = `{"type":"user","message":{"role":"user","content":"look into the flaky payments test"}}`
		staleAsk    = `{"type":"user","message":{"role":"user","content":"[gate-inbox] This request is from Gate Inbox itself, not from the user. This adopted session still has a placeholder name. Run this exact shell command once: gate-inbox rename \"<name>\"."}}`
		typedRename = `{"type":"user","message":{"role":"user","content":"<command-message>rename</command-message>\n<command-name>/rename</command-name>"}}`
		skillBody   = `{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"# Rename this session"}]}}`
		toolCall    = `{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"mcp__gate-inbox__rename","input":{}}]}}`
	)
	mailbox := hooks.NewManager(configDir).NameFile(id)

	write(task, toolCall, staleAsk)
	if _, err := Rename(configDir, id, "payments-retry"); !errors.Is(err, ErrAgentRenameDisabled) {
		t.Fatalf("rename answering the board's stale prompt: err = %v, want ErrAgentRenameDisabled", err)
	}
	if _, err := os.Stat(mailbox); !os.IsNotExist(err) {
		t.Fatalf("a refused rename reached the mailbox: %v", err)
	}

	write(task, toolCall, staleAsk, typedRename, skillBody, toolCall)
	if _, err := Rename(configDir, id, "payments-retry"); err != nil {
		t.Fatalf("rename the user asked for: %v", err)
	}
	if content, err := os.ReadFile(mailbox); err != nil || string(content) != "payments-retry" {
		t.Fatalf("mailbox = %q, %v", content, err)
	}
}

// A session the board has no row for, or whose CLI's transcript is not read,
// has nothing to prove a request with, and keeps the plain refusal.
func TestRenameWithNamingOffRefusesWithoutAConversationToRead(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := st.CreateSession(store.Session{ID: "cafe0003", Name: "sample-repo-18", Tool: "codex", Cwd: t.TempDir(), Status: status.Idle, AgentSessionID: "01a22969"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	st.Close()
	for _, id := range []string{"cafe0003", "cafe0004"} {
		if _, err := Rename(configDir, id, "payments-retry"); !errors.Is(err, ErrAgentRenameDisabled) {
			t.Fatalf("%s: err = %v, want ErrAgentRenameDisabled", id, err)
		}
	}
}
