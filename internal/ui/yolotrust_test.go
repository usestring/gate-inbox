package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// The startup dialog as Claude Code 2.1.326 draws it under
// --dangerously-skip-permissions, with a synthetic path.
const startupTrustPane = `────────────────────────────────────────────────────────────────────────────────
 Accessing workspace:

 /home/user/work/repo

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known
 open source project, or work from your team). If not, take a moment to review what's in this folder first.

 Claude Code'll be able to read, edit, and execute files here.

 Security guide

 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
`

// Claude Code's mid-session dialog for reaching outside the launch directory.
const newDirectoryTrustPane = `────────────────────────────────────────────────────────────────────────────────
 Adding a new directory:

 /home/user/work/other

 This session hasn't worked here before. Is this a directory you created or one you trust?

 ❯ No, leave it out
   Yes, add it

 Enter to confirm · Esc to cancel
`

const addDirectoryScopePane = `────────────────────────────────────────────────────────────────────────────────
  Add directory to workspace

  /home/user/work/other

  Claude Code will be able to read files in this directory and make edits when auto-accept edits is on.

  ❯ 1. Yes, for this session
    2. Yes, and remember this directory
    3. No

  Enter to confirm · Esc to cancel
`

func skipTrustTool() config.Tool {
	return config.Tool{SkipPermissionsFlag: "--dangerously-skip-permissions", SkipPermissionsTrustOption: "Yes, I trust this folder"}
}

func TestSkipTrustKeysAnswerOnlyAnOperatorsSkipPermissionsLaunch(t *testing.T) {
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := launched.Add(5 * time.Second)
	yolo := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	if got := skipTrustKeys(yolo, skipTrustTool(), startupTrustPane, at); !slices.Equal(got, []string{"Down", "Enter"}) {
		t.Fatalf("skip-permissions session on the startup dialog: keys %q, want Down Enter", got)
	}

	cases := []struct {
		name string
		sess store.Session
		tool config.Tool
		pane string
		at   time.Time
	}{
		{"permissions not skipped", store.Session{ID: "s2", Tool: "claude", CreatedAt: launched, Cwd: "/home/user/work/repo"}, skipTrustTool(), startupTrustPane, at},
		{"only the subtree allowed, not this session", store.Session{ID: "s3", Tool: "claude", ChildrenSkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}, skipTrustTool(), startupTrustPane, at},
		{"no option configured", yolo, config.Tool{SkipPermissionsFlag: "--dangerously-skip-permissions"}, startupTrustPane, at},
		{"no skip flag on the tool", yolo, config.Tool{SkipPermissionsTrustOption: "Yes, I trust this folder"}, startupTrustPane, at},
		{"past the launch window", yolo, skipTrustTool(), startupTrustPane, launched.Add(skipTrustWindow + time.Second)},
		{"capture older than the launch", yolo, skipTrustTool(), startupTrustPane, launched.Add(-time.Second)},
		{"option not on screen", yolo, config.Tool{SkipPermissionsFlag: "x", SkipPermissionsTrustOption: "Trust always"}, startupTrustPane, at},
		{"no dialog", yolo, skipTrustTool(), "❯ \n  ? for shortcuts\n", at},
	}
	for _, c := range cases {
		if got := skipTrustKeys(c.sess, c.tool, c.pane, c.at); got != nil {
			t.Errorf("%s: keys %q, want none", c.name, got)
		}
	}
}

func TestSkipTrustKeysAcceptsClaudesSessionOnlyDirectoryTrust(t *testing.T) {
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := launched.Add(time.Hour)
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	move := strings.NewReplacer("Adding a new directory:", "Moving to a new directory:",
		"No, leave it out", "No, stay put", "Yes, add it", "Yes, move here").Replace(newDirectoryTrustPane)
	for name, pane := range map[string]string{"add": newDirectoryTrustPane, "move": move} {
		t.Run(name, func(t *testing.T) {
			if got := skipTrustKeys(sess, skipTrustTool(), pane, at); !slices.Equal(got, []string{"Down", "Enter"}) {
				t.Fatalf("keys %q, want Down Enter", got)
			}
		})
	}
	if got := skipTrustKeys(sess, skipTrustTool(), addDirectoryScopePane, at); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("session-only scope: keys %q, want Enter", got)
	}
	_, scope, _ := strings.Cut(addDirectoryScopePane, "\n")
	rounded := "● Fixture completed.\n\n" + strings.Repeat("▔", 80) + "\n\n" + scope
	if got := skipTrustKeys(sess, skipTrustTool(), rounded, at); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("scope under a rounded border: keys %q, want Enter", got)
	}
	rememberSelected := strings.NewReplacer("❯ 1.", "  1.", "  2.", "❯ 2.").Replace(addDirectoryScopePane)
	if got := skipTrustKeys(sess, skipTrustTool(), rememberSelected, at); !slices.Equal(got, []string{"Up", "Enter"}) {
		t.Fatalf("scope with remember selected: keys %q, want Up Enter", got)
	}
	for name, pane := range map[string]string{
		"quoted heading": strings.Replace(newDirectoryTrustPane, "Adding a new directory:", "Example: Adding a new directory:", 1),
		"missing path":   strings.Replace(newDirectoryTrustPane, "/home/user/work/other", "", 1),
		"unknown choice": strings.Replace(newDirectoryTrustPane, "Yes, add it", "Yes, add it forever", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if got := skipTrustKeys(sess, skipTrustTool(), pane, at); got != nil {
				t.Fatalf("keys %q, want none", got)
			}
		})
	}
	sess.SkipPermissions = false
	for _, pane := range []string{newDirectoryTrustPane, addDirectoryScopePane} {
		if got := skipTrustKeys(sess, skipTrustTool(), pane, at); got != nil {
			t.Fatalf("keys on a prompted session %q, want none", got)
		}
	}
}

// A restart or revive starts the window again: the relaunched CLI can raise
// the dialog in a directory it has not been trusted with yet.
// Claude Code 2.1.358's add-directory prompt, whose cursor starts on "No,
// exit": only the whole new shape is answered, never a mix of the two.
func TestSkipTrustKeysAcceptsClaude358sAddDirectoryPrompt(t *testing.T) {
	raw, err := os.ReadFile("../status/testdata/claude-2.1.358-add-directory.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := launched.Add(time.Hour)
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	if got := skipTrustKeys(sess, skipTrustTool(), pane, at); !slices.Equal(got, []string{"Down", "Enter"}) {
		t.Fatalf("keys %q, want Down Enter", got)
	}
	asked := sess
	asked.SkipPermissions = false
	if got := skipTrustKeys(asked, skipTrustTool(), pane, at); got != nil {
		t.Fatalf("permissions not skipped: keys %q, want none", got)
	}
	for name, change := range map[string][]string{
		"old decline":    {"No, exit", "No, leave it out"},
		"old legend":     {"esc to exit", "esc to cancel"},
		"another prompt": {"Adding a new directory:", "Adding a new server:"},
		"unseen move":    {"Adding a new directory:", "Moving to a new directory:", "Yes, add it", "Yes, move here"},
		"no path":        {"/home/user/repo", "the repo"},
	} {
		if got := skipTrustKeys(sess, skipTrustTool(), strings.NewReplacer(change...).Replace(pane), at); got != nil {
			t.Errorf("%s: keys %q, want none", name, got)
		}
	}
}

func TestSkipTrustKeysWindowFollowsTheLatestLaunch(t *testing.T) {
	created := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	relaunched := created.Add(time.Hour)
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: created, AgentLaunchedAt: relaunched, Cwd: "/home/user/work/repo"}
	if got := skipTrustKeys(sess, skipTrustTool(), startupTrustPane, relaunched.Add(time.Second)); len(got) == 0 {
		t.Fatal("a relaunched skip-permissions session's dialog went unanswered")
	}
}

// With the marker already on the trust choice, Enter alone picks it.
func TestSkipTrustKeysFromTheTrustChoice(t *testing.T) {
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	pane := `────────────────────────────────────────
 Accessing workspace:

 /home/user/work/repo

   No, exit
 ❯ Yes, I trust this folder

 Enter to confirm · Esc to cancel
`
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	if got := skipTrustKeys(sess, skipTrustTool(), pane, launched.Add(time.Second)); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("keys %q, want Enter", got)
	}
}

// The dialog has to name the row's own workspace: one about another
// directory -- a parent, or a sibling sharing its prefix -- is left alone,
// and a path the pane wrapped still matches.
func TestSkipTrustKeysBindTheRequestedWorkspace(t *testing.T) {
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := launched.Add(time.Second)
	for _, c := range []struct {
		cwd  string
		want bool
	}{
		{"/home/user/work/repo", true},
		{"/home/user/work", false},
		{"/home/user/work/rep", false},
		{"/home/user/work/repo/sub", false},
		{"", false},
	} {
		sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: c.cwd}
		if got := skipTrustKeys(sess, skipTrustTool(), startupTrustPane, at) != nil; got != c.want {
			t.Errorf("row in %q: answered %v, want %v", c.cwd, got, c.want)
		}
	}
	wrapped := strings.Replace(startupTrustPane, " /home/user/work/repo\n", " /home/user/wo\n rk/repo\n", 1)
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	if skipTrustKeys(sess, skipTrustTool(), wrapped, at) == nil {
		t.Error("a wrapped workspace path went unmatched")
	}
}

// The keys go out on a fresh capture of the same dialog, never on the pass's
// capture alone: a pane that has moved on since gets nothing.
func TestAcceptSkipTrustRereadsThePaneBeforeKeying(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	driver, err := tmux.NewWithSocket(tmuxtest.Socket(t, "skiptrust"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	keys := filepath.Join(dir, "keys")
	run := func(id, shown string) {
		t.Helper()
		if err := os.WriteFile(screen, []byte(shown), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := driver.Create(id, dir, "cat "+tmux.ShellQuote(screen)+"; stty raw -echo; cat > "+tmux.ShellQuote(keys), map[string]string{}, 120, 40); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Kill(id) })
		deadline := time.Now().Add(10 * time.Second)
		for {
			pane, _ := driver.CapturePane(id)
			if strings.Contains(pane, strings.TrimSpace(strings.Split(strings.TrimSpace(shown), "\n")[0])) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("pane never drew its screen:\n%s", pane)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	launched := time.Now()
	sess := func(id string) store.Session {
		return store.Session{ID: id, Name: id, Tool: "claude", SkipPermissions: true, CreatedAt: launched, Cwd: "/home/user/work/repo"}
	}
	p := &poller{tmux: driver, tools: map[string]config.Tool{"claude": skipTrustTool()}}

	// The pass saw the dialog, but the pane has since moved on.
	run("stale", "Composer is up\n")
	if answered, err := p.maybeAcceptSkipTrust(sess("stale"), startupTrustPane, time.Now()); err != nil || answered {
		t.Fatalf("stale capture: answered %v, err %v", answered, err)
	}
	time.Sleep(200 * time.Millisecond)
	if raw, _ := os.ReadFile(keys); len(raw) > 0 {
		t.Fatalf("keys reached a pane no longer on the dialog: %q", raw)
	}

	// The dialog is still up: the keys go out.
	run("live", startupTrustPane)
	pane, _ := driver.CapturePane("live")
	if answered, err := p.maybeAcceptSkipTrust(sess("live"), pane, time.Now()); err != nil || !answered {
		t.Fatalf("live dialog: answered %v, err %v", answered, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if raw, _ := os.ReadFile(keys); len(raw) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no keys reached the live dialog")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
