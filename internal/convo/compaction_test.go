package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The records Claude Code 2.1.358 appends when it compacts a conversation
// that is resting between turns, trimmed: the boundary, the summary it sends
// the model as a user message, the attachments it restores, and the notice.
var idleCompaction = []string{
	`{"type":"system","subtype":"compact_boundary","content":"Conversation compacted","isMeta":false}`,
	`{"type":"user","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. The summary below covers the earlier portion of the conversation."}}`,
	`{"type":"attachment","attachment":{"type":"compact_file_reference"}}`,
	`{"type":"attachment","attachment":{"type":"invoked_skills"}}`,
	`{"type":"system","subtype":"informational","tag":"compacted_while_away","isMeta":false,"content":"Compacted while idle"}`,
	`{"type":"last-prompt","lastPrompt":"write the plan"}`,
}

func compactedTranscript(t *testing.T) string {
	t.Helper()
	lines := append([]string{
		`{"type":"user","message":{"role":"user","content":"write the plan"}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"The plan is ready and the PR is open."}]}}`,
		`{"type":"system","subtype":"turn_duration"}`,
	}, idleCompaction...)
	path := filepath.Join(t.TempDir(), "c.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Live 2026-12-27: read_session on a session compacted while idle returned a
// status and no last result. The summary record read as a new prompt with no
// reply yet, so the answer the session had given was not the latest reply.
func TestTheLastAnswerSurvivesAnIdleCompaction(t *testing.T) {
	delta, err := Since(compactedTranscript(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := delta.LastTurn(); got != "The plan is ready and the PR is open." {
		t.Fatalf("LastTurn = %q, want the answer before the compaction", got)
	}
	if len(delta.Prompts) != 1 || delta.Prompts[0] != "write the plan" {
		t.Fatalf("Prompts = %q, want only the prompt the operator typed", delta.Prompts)
	}
}

// The summary is not a prompt waiting on the model either: a conversation
// compacted after its turn ended has no turn open.
func TestAnIdleCompactionLeavesNoTurnOpen(t *testing.T) {
	if ClaudeTurnOpen(compactedTranscript(t)) {
		t.Fatal("an idle-compacted conversation read as mid-turn")
	}
}
