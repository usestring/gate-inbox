package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestHookAskAnsweredPrintsTheLedgerNote(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordAnswer(store.DialogAnswer{TargetSession: "child001", TargetToolUseID: "toolu_1",
		QuestionHash: "h", Answer: "Yes", BySession: "parent01", Mode: store.AnswerByAgent}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	payload := `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"toolu_1"}`
	var out bytes.Buffer
	if err := RunHook(strings.NewReader(payload), &out, []string{"ask-answered"}, "child001", configDir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"classifierContext"`) || !strings.Contains(out.String(), "parent01") {
		t.Fatalf("hook printed %q, want the agent note", out.String())
	}
	for _, args := range [][]string{nil, {"unknown"}, {"ask-answered", "extra"}} {
		out.Reset()
		if err := RunHook(strings.NewReader(payload), &out, args, "child001", configDir); err != nil || out.Len() != 0 {
			t.Fatalf("RunHook(%v) = %q, %v; want silence and no error", args, out.String(), err)
		}
	}
}

// A launched session's SessionStart leaves the conversation its payload
// names for the poller, which is the first place a conversation Claude Code
// went on with under a new id shows. A payload without a usable id leaves
// nothing.
func TestHookSessionStartReportsTheConversation(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)
	m := hooks.NewManager(configDir)
	if err := os.MkdirAll(m.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(payload string) {
		t.Helper()
		var out bytes.Buffer
		if err := RunHook(strings.NewReader(payload), &out, []string{"session-start"}, "launch01", configDir); err != nil {
			t.Fatal(err)
		}
	}
	start(`{"hook_event_name":"SessionStart","source":"resume","session_id":"../../etc/passwd"}`)
	if got, found := m.ReadConversation("launch01"); found {
		t.Fatalf("a payload without a usable id left %q", got)
	}
	const continued = "4b5c6d7e-8f90-4a1b-9c2d-3e4f5a6b7c8d"
	start(`{"hook_event_name":"SessionStart","source":"resume","session_id":"` + continued + `"}`)
	if got, _ := m.ReadConversation("launch01"); got != continued {
		t.Fatalf("the mailbox holds %q, want %s", got, continued)
	}
}
