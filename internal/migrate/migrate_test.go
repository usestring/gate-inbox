package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fixtureRoots(t *testing.T) Roots {
	t.Helper()
	return Roots{ClaudeHome: t.TempDir(), CodexRoot: t.TempDir()}
}

func TestLocateFindsAClaudeTranscriptUnderTheProjectDirectory(t *testing.T) {
	roots := fixtureRoots(t)
	cwd := "/home/dev/repos/app"
	want := filepath.Join(roots.ClaudeHome, "projects", "-home-dev-repos-app", "abc-123.jsonl")
	writeFile(t, want, `{"type":"user"}`+"\n")
	source := store.Session{ID: "s1", Name: "app", Cwd: cwd, AgentSessionID: "abc-123"}

	got, err := Locate(roots, "claude", config.Tool{Command: "claude"}, source)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != want || got.Command != "" || !strings.Contains(got.Format, "Claude Code") {
		t.Fatalf("transcript = %+v", got)
	}
}

// A wrapper named for what it runs ("cc" running claude) is read by its
// session_store, so a custom block still resolves when it names one.
func TestLocateReadsTheFormatOffSessionStore(t *testing.T) {
	roots := fixtureRoots(t)
	want := filepath.Join(roots.CodexRoot, "2026", "09", "06", "rollout-2026-09-06T01-02-03-0192abcd.jsonl")
	writeFile(t, want, `{"type":"session_meta"}`+"\n")
	source := store.Session{ID: "s1", Name: "app", Cwd: "/x", AgentSessionID: "0192abcd"}

	got, err := Locate(roots, "cx", config.Tool{Command: "codex", SessionStore: "codex"}, source)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != want || !strings.Contains(got.Format, "Codex") {
		t.Fatalf("transcript = %+v", got)
	}
}

func TestLocateUsesTheNewestValidatedCodexRolloutAfterResume(t *testing.T) {
	roots := fixtureRoots(t)
	dir := filepath.Join(roots.CodexRoot, "2026", "11", "29")
	source := store.Session{ID: "s1", Name: "app", AgentSessionID: "original"}
	const meta = `{"type":"session_meta","payload":{"id":"original"}}` + "\n"
	writeFile(t, filepath.Join(dir, "rollout-2026-11-29T01-00-00-original.jsonl"), meta)
	want := filepath.Join(dir, "rollout-2026-11-29T02-00-00-original_resume.jsonl")
	writeFile(t, want, meta)
	writeFile(t, filepath.Join(dir, "rollout-2026-11-29T03-00-00-original_unrelated.jsonl"), `{"type":"session_meta","payload":{"id":"another"}}`+"\n")

	got, err := Locate(roots, "codex", config.Tool{}, source)
	if err != nil || got.Path != want {
		t.Fatalf("transcript = %q, err = %v, want %q", got.Path, err, want)
	}
}

func TestLocateHandsOpenCodeOverAsAnExportCommand(t *testing.T) {
	source := store.Session{ID: "s1", Name: "app", Cwd: "/x", AgentSessionID: "ses_01'x"}
	got, err := Locate(fixtureRoots(t), "opencode", config.Tool{Command: "opencode", SessionStore: "opencode"}, source)
	if err != nil {
		t.Fatal(err)
	}
	if want := `opencode session export 'ses_01'\''x'`; got.Path != "" || got.Command != want {
		t.Fatalf("transcript = %+v, want command %q", got, want)
	}
}

func TestLocateRefusesWhatItCannotRead(t *testing.T) {
	roots := fixtureRoots(t)
	cases := []struct {
		name   string
		tool   string
		cfg    config.Tool
		source store.Session
		want   string
	}{
		{"a shell", "terminal", config.Tool{Shell: true}, store.Session{Name: "sh", AgentSessionID: "x"}, "is a shell"},
		{"no conversation id", "claude", config.Tool{Command: "claude"}, store.Session{Name: "fresh"}, "no captured conversation id"},
		{"no transcript yet", "claude", config.Tool{Command: "claude"}, store.Session{Name: "new", Cwd: "/x", AgentSessionID: "missing"}, "no claude transcript on disk"},
		{"an unknown store", "grok", config.Tool{Command: "grok"}, store.Session{Name: "g", AgentSessionID: "x"}, "cannot locate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Locate(roots, tc.tool, tc.cfg, tc.source)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPromptNamesTheSourceTheFileAndHowToReadIt(t *testing.T) {
	brief := Brief{
		Source:     store.Session{ID: "cafe0001", Name: "payments-fix", Cwd: "/repo"},
		SourceTool: "claude",
		Transcript: Transcript{Path: "/home/dev/.claude/projects/-repo/abc.jsonl", Format: formatNotes["claude"]},
	}
	prompt := Prompt(brief)
	for _, want := range []string{
		"ran on claude", `"payments-fix" (id cafe0001)`, "/repo",
		"Its full transcript is the file /home/dev/.claude/projects/-repo/abc.jsonl",
		`"type":"user"`, "start from its end", "continue the work exactly where it left off",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "still running") {
		t.Fatalf("a stopped source must not be offered as someone to ask:\n%s", prompt)
	}
	if strings.HasPrefix(prompt, "[gate-inbox]") {
		t.Fatalf("a launch prompt carries no manager band:\n%s", prompt)
	}
}

func TestPromptOffersALiveSourceThroughTheManagersOwnActions(t *testing.T) {
	brief := Brief{
		Source:        store.Session{ID: "cafe0001", Name: "payments-fix", Cwd: "/repo"},
		SourceTool:    "codex",
		Transcript:    Transcript{Command: "opencode export 'x'"},
		SourceRunning: true,
		ReadAction:    "read_session",
		SendAction:    "send_session",
	}
	prompt := Prompt(brief)
	for _, want := range []string{
		"prints from this command, run here: opencode export 'x'",
		"still running as Gate Inbox session cafe0001", "ask it with send_session", "read its answer with read_session",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, prompt)
		}
	}
}

// The new row is the same agent carrying on, so it keeps the priority the
// source was given and the session that spawned it: drawn under a root,
// a hoisted grandchild's owner is not the root it is filed under.
func TestNewSessionKeepsTheSourcesPriorityAndSpawner(t *testing.T) {
	source := store.Session{ID: "src", Name: "app", Cwd: "/x", ParentID: "root", SpawnedBy: "spawner", Priority: priority.Urgent, TrackUsageAs: "fixer"}
	got := NewSession("new", "app-claude", "claude", false, source, launch.Plan{})
	if got.Priority != priority.Urgent || got.SpawnedBy != "spawner" || got.MigrationID != "src" || got.TrackUsageAs != "fixer" {
		t.Fatalf("new session = %+v", got)
	}
}

// A typed name is the operator's. The "<source>-<tool>" default is nobody's,
// so it keeps whatever the source's name was: a placeholder stays one the
// title pass may replace, rather than being pinned as the operator's.
func TestNewSessionKeepsTheSourcesNameSourceForTheDefaultName(t *testing.T) {
	for _, from := range []string{store.SourceDerived, store.SourceTitle, store.SourceAgent, store.SourceUser} {
		source := store.Session{ID: "src", Name: "app-9", Cwd: "/x", NameSource: from}
		if got := NewSession("new", "app-9-claude", "claude", false, source, launch.Plan{}).NameSource; got != from {
			t.Errorf("default name from a %s source took name source %q", from, got)
		}
		if got := NewSession("new", "payments", "claude", true, source, launch.Plan{}).NameSource; got != store.SourceUser {
			t.Errorf("typed name from a %s source took name source %q", from, got)
		}
	}
}
