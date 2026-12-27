package agentsession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeAgeTranscript writes entries as the transcript of a conversation in
// cwd under a scratch HOME, and returns that cwd and the conversation id.
func writeAgeTranscript(t *testing.T, entries []map[string]any) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	id := "00000000-0000-4000-8000-000000000001"
	path, err := ClaudeTranscriptPath(cwd, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return cwd, id
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// idleCompactionEntries is what Claude Code 2.1.358 writes when it compacts
// an idle conversation at at, carrying one running shell over; pad widens
// the summary to push the turn out of the tail window.
func idleCompactionEntries(at time.Time, pad int) []map[string]any {
	return []map[string]any{
		{"type": "pr-link", "prNumber": 1, "timestamp": stamp(at)},
		{"type": "system", "subtype": "compact_boundary", "content": "Conversation compacted", "timestamp": stamp(at)},
		{"type": "user", "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "This session is being continued" + strings.Repeat(" .", pad)}, "timestamp": stamp(at.Add(-10 * time.Millisecond))},
		{"type": "attachment", "attachment": map[string]any{"type": "compact_file_reference"}, "timestamp": stamp(at.Add(15 * time.Millisecond))},
		{"type": "attachment", "attachment": map[string]any{"type": "task_status", "taskId": "b0000000a", "status": "running"}, "timestamp": stamp(at.Add(15 * time.Millisecond))},
		{"type": "attachment", "attachment": map[string]any{"type": "skill_listing"}, "timestamp": stamp(at.Add(30 * time.Millisecond))},
		{"type": "system", "subtype": "informational", "tag": "compacted_while_away", "level": "notice", "content": "Compacted while idle, before the prompt cache expired", "timestamp": stamp(at.Add(600 * time.Millisecond))},
		{"type": "last-prompt", "lastPrompt": "carry on"},
		{"type": "ai-title", "aiTitle": "A task"},
		{"type": "pr-link", "prNumber": 1, "timestamp": stamp(at.Add(750 * time.Millisecond))},
	}
}

func reply(at time.Time) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Done."}}}, "timestamp": stamp(at)}
}

// Live 2026-12-27: an idle compaction 55 minutes after the turn ended wrote
// its own entries, and the quiet clock under a "1 shell still running" tail
// started again from it.
func TestTranscriptAgeLooksPastAnIdleCompaction(t *testing.T) {
	turnEnd := time.Date(2026, 12, 27, 8, 47, 0, 0, time.UTC)
	compacted := turnEnd.Add(55 * time.Minute)
	now := turnEnd.Add(70 * time.Minute)
	for _, tc := range []struct {
		name string
		pad  int
	}{
		{"compaction in the tail", 10},
		{"compaction longer than the tail", claudeTailBytes/2 + 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := append([]map[string]any{reply(turnEnd)}, idleCompactionEntries(compacted, tc.pad)...)
			cwd, id := writeAgeTranscript(t, entries)
			age, ok := ClaudeTranscriptAge(cwd, id, now)
			if !ok || age != 70*time.Minute {
				t.Fatalf("age = %v, %v; want 70m from the turn's own reply", age, ok)
			}
		})
	}
}

// A turn after the compaction is the conversation writing again.
func TestTranscriptAgeCountsATurnAfterAnIdleCompaction(t *testing.T) {
	turnEnd := time.Date(2026, 12, 27, 8, 47, 0, 0, time.UTC)
	compacted := turnEnd.Add(55 * time.Minute)
	entries := append([]map[string]any{reply(turnEnd)}, idleCompactionEntries(compacted, 10)...)
	entries = append(entries, reply(compacted.Add(2*time.Minute)))
	cwd, id := writeAgeTranscript(t, entries)
	age, ok := ClaudeTranscriptAge(cwd, id, compacted.Add(5*time.Minute))
	if !ok || age != 3*time.Minute {
		t.Fatalf("age = %v, %v; want 3m from the newer reply", age, ok)
	}
}

// A compaction in the middle of a turn writes no idle notice; it is part of
// the turn, so it counts as the conversation writing, as before.
func TestTranscriptAgeCountsAMidTurnCompaction(t *testing.T) {
	start := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	compacted := start.Add(10 * time.Minute)
	var entries []map[string]any
	entries = append(entries, reply(start))
	for _, entry := range idleCompactionEntries(compacted, 10) {
		if entry["tag"] == "compacted_while_away" {
			continue
		}
		entries = append(entries, entry)
	}
	cwd, id := writeAgeTranscript(t, entries)
	age, ok := ClaudeTranscriptAge(cwd, id, compacted.Add(time.Minute))
	if !ok || age > 2*time.Minute {
		t.Fatalf("age = %v, %v; a mid-turn compaction is the turn writing", age, ok)
	}
}
