package resumecheck

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/store"
)

func writeTranscript(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeHandoff(t *testing.T, configDir, name string) string {
	t.Helper()
	path := filepath.Join(configDir, "extensions", "auto-handoff", "handoffs", name)
	writeTranscript(t, path)
	return path
}

// A Claude row whose transcript was deleted is refused before anything
// launches, in words that say so and name the row's newest handoff note.
func TestCheckTranscriptRefusesADeletedConversationAndNamesItsHandoff(t *testing.T) {
	claudeHome, vault, configDir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeHome, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(convo.UseTranscriptRoots(claudeHome, vault))
	t.Setenv(config.HomeEnv, configDir)
	writeHandoff(t, configDir, "20261001-100000-row00001-handoff.md")
	newest := writeHandoff(t, configDir, "20261005-150609-row00001-handoff.md")
	writeHandoff(t, configDir, "20261009-150609-0ther000-handoff.md")

	tool := config.Tool{Command: "claude", ResumeByIDCommand: "claude --resume {id}"}
	sess := store.Session{ID: "row00001", Tool: "claude", Cwd: t.TempDir(), AgentSessionID: "conv-deleted"}
	err := CheckTranscript("claude", tool, sess)
	var gone *TranscriptGoneError
	if !errors.As(err, &gone) {
		t.Fatalf("CheckTranscript = %v, want a TranscriptGoneError", err)
	}
	if gone.Handoff != newest {
		t.Fatalf("handoff = %q, want the newest note %q", gone.Handoff, newest)
	}
	for _, want := range []string{"transcript was deleted", "conv-deleted.jsonl", newest} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
	if err := MissingTranscript("claude", tool, sess); !errors.As(err, &gone) {
		t.Fatalf("MissingTranscript = %v, want the same refusal", err)
	}

	// A row with no note says that too, rather than naming nothing.
	sess.ID = "nonote01"
	if err := CheckTranscript("claude", tool, sess); err == nil || !strings.Contains(err.Error(), "no auto-handoff note") {
		t.Fatalf("CheckTranscript without a note = %v", err)
	}

	// Only a Claude resume by id reads a Claude transcript.
	for name, other := range map[string]config.Tool{
		"codex":  {Command: "codex", ResumeByIDCommand: "codex resume {id}"},
		"claude": {Command: "claude"},
	} {
		if err := CheckTranscript(name, other, sess); err != nil {
			t.Fatalf("%s %+v: CheckTranscript = %v, want nothing to check", name, other, err)
		}
	}
	// A tool under another name that keeps Claude's format is checked.
	wrapped := config.Tool{Command: "my-claude", ResumeByIDCommand: "my-claude --resume {id}", SessionStore: "claude"}
	if err := CheckTranscript("work", wrapped, sess); !errors.As(err, &gone) {
		t.Fatalf("CheckTranscript on a claude-format tool = %v, want a refusal", err)
	}
}

// A transcript the vault still holds is linked back and the resume goes on.
func TestCheckTranscriptRestoresAVaultCopy(t *testing.T) {
	claudeHome, vault := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeHome, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(convo.UseTranscriptRoots(claudeHome, vault))
	t.Setenv(config.HomeEnv, t.TempDir())
	cwd := t.TempDir()
	path, state := convo.ClaudeTranscriptState(cwd, "conv-held")
	if state != convo.TranscriptGone {
		t.Fatalf("state before the vault copy = %d", state)
	}
	rel, err := filepath.Rel(filepath.Join(claudeHome, "projects"), path)
	if err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, filepath.Join(vault, "projects", rel))

	tool := config.Tool{Command: "claude", ResumeByIDCommand: "claude --resume {id}"}
	sess := store.Session{ID: "held0001", Tool: "claude", Cwd: cwd, AgentSessionID: "conv-held"}
	if err := MissingTranscript("claude", tool, sess); err != nil {
		t.Fatalf("MissingTranscript on a vault copy = %v, want resumable", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("MissingTranscript relinked the transcript; only CheckTranscript may")
	}
	if err := CheckTranscript("claude", tool, sess); err != nil {
		t.Fatalf("CheckTranscript = %v, want the vault copy restored", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("transcript not restored to %s: %v", path, err)
	}
}
