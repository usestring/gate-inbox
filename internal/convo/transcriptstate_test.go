package convo

import (
	"os"
	"path/filepath"
	"testing"
)

// transcriptFixture is a Claude home and a transcript vault in scratch
// directories, with the check pointed at them for the test.
type transcriptFixture struct {
	claudeHome, vault, cwd string
}

func newTranscriptFixture(t *testing.T) transcriptFixture {
	t.Helper()
	f := transcriptFixture{claudeHome: t.TempDir(), vault: t.TempDir(), cwd: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(f.claudeHome, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(UseTranscriptRoots(f.claudeHome, f.vault))
	return f
}

// write puts a transcript for id under root's projects directory, in the
// project for dir.
func (f transcriptFixture) write(t *testing.T, root, dir, id string) string {
	t.Helper()
	path := filepath.Join(root, "projects", projectDir(resolveDir(dir)), id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeTranscriptStateFindsWhatAResumeWould(t *testing.T) {
	f := newTranscriptFixture(t)
	f.write(t, f.claudeHome, f.cwd, "here")
	// Resumed from another directory: the transcript lives under that
	// project, and `claude --resume` still finds it.
	f.write(t, f.claudeHome, t.TempDir(), "elsewhere")
	f.write(t, f.vault, f.cwd, "held")

	for id, want := range map[string]TranscriptState{
		"here":      TranscriptPresent,
		"elsewhere": TranscriptPresent,
		"held":      TranscriptInVault,
		"deleted":   TranscriptGone,
	} {
		if _, got := ClaudeTranscriptState(f.cwd, id); got != want {
			t.Errorf("%s: state = %d, want %d", id, got, want)
		}
	}
	if !ClaudeTranscriptGone("deleted") || ClaudeTranscriptGone("held") || ClaudeTranscriptGone("elsewhere") {
		t.Fatal("ClaudeTranscriptGone must report only the transcript held nowhere")
	}
}

// The relink puts the vault's inode back where Claude Code reads it, so the
// resumed conversation's appends reach the vault copy too.
func TestRestoreClaudeTranscriptLinksTheVaultCopyBack(t *testing.T) {
	f := newTranscriptFixture(t)
	held := f.write(t, f.vault, f.cwd, "held")

	path, err := RestoreClaudeTranscript(f.cwd, "held")
	if err != nil {
		t.Fatalf("RestoreClaudeTranscript: %v", err)
	}
	want := filepath.Join(f.claudeHome, "projects", projectDir(resolveDir(f.cwd)), "held.jsonl")
	if path != want {
		t.Fatalf("restored to %s, want %s", path, want)
	}
	a, errA := os.Stat(path)
	b, errB := os.Stat(held)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Fatalf("restored file is not the vault's inode (%v, %v)", errA, errB)
	}
	if _, state := ClaudeTranscriptState(f.cwd, "held"); state != TranscriptPresent {
		t.Fatalf("after restore state = %d, want present", state)
	}
	if _, err := RestoreClaudeTranscript(f.cwd, "deleted"); err == nil {
		t.Fatal("restoring a transcript the vault does not hold must fail")
	}
}

// With nowhere to look, nothing is called gone: a check that cannot see
// Claude's files must not refuse a resume the CLI could make.
func TestClaudeTranscriptStateWithNoClaudeHomeClaimsNothing(t *testing.T) {
	t.Cleanup(UseTranscriptRoots("", ""))
	if _, state := ClaudeTranscriptState(t.TempDir(), "anything"); state != TranscriptPresent {
		t.Fatalf("state = %d, want present", state)
	}
}
