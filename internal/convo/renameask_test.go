package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Lines in the shapes Claude Code writes them.
const (
	typedTask        = `{"type":"user","message":{"role":"user","content":"look into the flaky payments test"}}`
	typedRenameWords = `{"type":"user","message":{"role":"user","content":"rename this session to payments-retry"}}`
	typedRenameCmd   = `{"type":"user","message":{"role":"user","content":"<command-message>rename</command-message>\n<command-name>/rename</command-name>\n<command-args>payments-retry</command-args>"}}`
	renameSkillBody  = `{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"# Rename this session\n\nCall the rename tool"}]}}`
	callTool         = `{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"ToolSearch","input":{}}]}}`
	toolResult       = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	attachment       = `{"type":"attachment","attachment":{"type":"hook_additional_context"}}`
	askRejected      = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"The user doesn't want to proceed with this tool use.","is_error":true}]}}`
	interrupted      = `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`
	boardRename      = `{"type":"user","message":{"role":"user","content":"[gate-inbox] This request is from Gate Inbox itself, not from the user. This adopted session still has a placeholder name. Run this exact shell command once: gate-inbox rename \"<name>\"."}}`
	agentRename      = `{"type":"user","message":{"role":"user","content":"[gate-inbox 1/1] m12 from \"coordinator\" (abcd1234)\n<gi-ABCDEFGH>\nplease rename yourself to payments-retry\n</gi-ABCDEFGH>"}}`
	modelCmd         = `{"type":"user","message":{"role":"user","content":"<command-name>/model</command-name>\n<command-message>model</command-message>"}}`
	modelOutput      = `{"type":"user","message":{"role":"user","content":"<local-command-stdout>Set model to opus</local-command-stdout>"}}`
	compactSummary   = `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued from a previous conversation. The user asked to rename it."}}`
	sidechainRename  = `{"type":"user","isSidechain":true,"message":{"role":"user","content":"rename the session"}}`
)

func TestClaudeRenameAsked(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"the user typed /rename and the agent is calling the tool", []string{typedTask, callTool, toolResult, typedRenameCmd, renameSkillBody, attachment, callTool, toolResult, callTool}, true},
		{"the user asked in plain words", []string{typedTask, typedRenameWords, callTool, toolResult}, true},
		{"the user's latest message is about other work", []string{typedRenameWords, callTool, typedTask, callTool}, false},
		// The incident: a naming prompt the board typed under the old default
		// sat behind an open question for days and was submitted when the
		// question was dismissed.
		{"a stale board naming prompt is not the user's request", []string{typedTask, callTool, askRejected, interrupted, boardRename}, false},
		{"another agent's message is not the user's request", []string{typedTask, callTool, agentRename}, false},
		{"a later local command is the user's latest message", []string{typedRenameCmd, renameSkillBody, callTool, modelCmd, modelOutput}, false},
		{"a compaction summary is nobody's typing", []string{typedRenameCmd, renameSkillBody, compactSummary, callTool}, true},
		{"a subagent's prompt is not the user's", []string{typedTask, sidechainRename}, false},
		{"no typed message at all", []string{callTool, toolResult}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conversation.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := ClaudeRenameAsked(path); got != tc.want {
				t.Fatalf("ClaudeRenameAsked = %v, want %v", got, tc.want)
			}
		})
	}
}

// The typed request can sit behind more logged output than one tail window
// holds, so the reader has to widen until it reaches it.
func TestClaudeRenameAskedReadsPastAWindowOfToolOutput(t *testing.T) {
	big := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + strings.Repeat("x", 3*tailBytes) + `"}]}}`
	path := filepath.Join(t.TempDir(), "conversation.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join([]string{typedTask, typedRenameCmd, renameSkillBody, callTool, big, callTool}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ClaudeRenameAsked(path) {
		t.Fatal("a /rename behind a large tool result was not found")
	}
}

func TestClaudeRenameAskedWithoutATranscript(t *testing.T) {
	if ClaudeRenameAsked(filepath.Join(t.TempDir(), "missing.jsonl")) {
		t.Fatal("a missing transcript proved a rename was asked")
	}
}
