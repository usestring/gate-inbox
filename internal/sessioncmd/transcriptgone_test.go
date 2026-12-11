package sessioncmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// transcriptRoots turns the transcript check on for one test, against a
// scratch Claude home and vault. Serial: the roots are the process's.
func transcriptRoots(t *testing.T) (claudeHome, vault string) {
	t.Helper()
	claudeHome, vault = t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeHome, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(convo.UseTranscriptRoots(claudeHome, vault))
	return claudeHome, vault
}

// A hibernated Claude row whose transcript was deleted is not offered as
// resting, and reviving it or messaging it says the transcript is gone and
// where the row's handoff note is, instead of launching `claude --resume`
// on a conversation the CLI cannot find.
func TestARowWithADeletedTranscriptIsNotResumed(t *testing.T) {
	transcriptRoots(t)
	configDir := t.TempDir()
	t.Setenv(config.HomeEnv, configDir)
	note := filepath.Join(configDir, "extensions", "auto-handoff", "handoffs", "20261005-150609-gone0042-handoff.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("# handoff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newSessionHarness(t)
	gone := childRow(t, h, store.Session{ID: "gone0042", Name: "triaged-long-ago", Tool: "claude", Status: status.Dead, Cwd: t.TempDir(), AgentSessionID: "conv-deleted"}, false)
	if err := h.store.AddHibernated([]string{gone.ID}); err != nil {
		t.Fatal(err)
	}

	list, err := h.sessions.List(h.caller.ID, ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, sess := range list.Sessions {
		if sess.ID == gone.ID && sess.Status != status.Dead {
			t.Fatalf("listed as %s; a row that cannot be resumed is not hibernating", sess.Status)
		}
	}

	_, err = h.sessions.Revive(h.caller.ID, gone.ID)
	if err == nil || !strings.Contains(err.Error(), "transcript was deleted") || !strings.Contains(err.Error(), note) {
		t.Fatalf("Revive = %v; want the deleted transcript and the handoff note named", err)
	}
	if h.driver.Exists(gone.ID) {
		t.Fatal("Revive launched a pane for a conversation that cannot be resumed")
	}

	_, err = h.sessions.Send(h.caller.ID, gone.ID, "still there?", "", false)
	if err == nil || !strings.Contains(err.Error(), "transcript was deleted") {
		t.Fatalf("Send = %v; want the deleted transcript named", err)
	}
	if h.driver.Exists(gone.ID) {
		t.Fatal("Send woke a conversation that cannot be resumed")
	}
}

// A transcript deleted from Claude's projects but held by the vault is
// linked back, and the row resumes on its own conversation.
func TestARowWhoseTranscriptTheVaultHoldsIsRestoredAndResumed(t *testing.T) {
	claudeHome, vault := transcriptRoots(t)
	h := newSessionHarness(t)
	cwd := t.TempDir()
	held := childRow(t, h, store.Session{ID: "held0042", Name: "kept-by-the-vault", Tool: "claude", Status: status.Dead, Cwd: cwd, AgentSessionID: "conv-held"}, false)
	path, _ := convo.ClaudeTranscriptState(cwd, "conv-held")
	rel, err := filepath.Rel(filepath.Join(claudeHome, "projects"), path)
	if err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(vault, "projects", rel)
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := h.sessions.Revive(h.caller.ID, held.ID); err != nil {
		t.Fatalf("Revive: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the vault copy was not linked back to %s: %v", path, err)
	}
	if !h.driver.Exists(held.ID) {
		t.Fatal("the restored conversation was not resumed")
	}
}
