package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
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
 Moving to a new directory:

 /home/user/work/other

 Is this a directory you created or one you trust?

 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
`

func skipTrustTool() config.Tool {
	return config.Tool{SkipPermissionsFlag: "--dangerously-skip-permissions", SkipPermissionsTrustOption: "Yes, I trust this folder"}
}

func TestSkipTrustKeysAnswerOnlyAnOperatorsSkipPermissionsLaunch(t *testing.T) {
	launched := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := launched.Add(5 * time.Second)
	yolo := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched}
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
		{"permissions not skipped", store.Session{ID: "s2", Tool: "claude", CreatedAt: launched}, skipTrustTool(), startupTrustPane, at},
		{"only the subtree allowed, not this session", store.Session{ID: "s3", Tool: "claude", ChildrenSkipPermissions: true, CreatedAt: launched}, skipTrustTool(), startupTrustPane, at},
		{"no option configured", yolo, config.Tool{SkipPermissionsFlag: "--dangerously-skip-permissions"}, startupTrustPane, at},
		{"no skip flag on the tool", yolo, config.Tool{SkipPermissionsTrustOption: "Yes, I trust this folder"}, startupTrustPane, at},
		{"past the launch window", yolo, skipTrustTool(), startupTrustPane, launched.Add(skipTrustWindow + time.Second)},
		{"capture older than the launch", yolo, skipTrustTool(), startupTrustPane, launched.Add(-time.Second)},
		{"mid-session new-directory dialog", yolo, skipTrustTool(), newDirectoryTrustPane, at},
		{"option not on screen", yolo, config.Tool{SkipPermissionsFlag: "x", SkipPermissionsTrustOption: "Trust always"}, startupTrustPane, at},
		{"no dialog", yolo, skipTrustTool(), "❯ \n  ? for shortcuts\n", at},
	}
	for _, c := range cases {
		if got := skipTrustKeys(c.sess, c.tool, c.pane, c.at); got != nil {
			t.Errorf("%s: keys %q, want none", c.name, got)
		}
	}
}

// A restart or revive starts the window again: the relaunched CLI can raise
// the dialog in a directory it has not been trusted with yet.
func TestSkipTrustKeysWindowFollowsTheLatestLaunch(t *testing.T) {
	created := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	relaunched := created.Add(time.Hour)
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: created, AgentLaunchedAt: relaunched}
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
	sess := store.Session{ID: "s1", Tool: "claude", SkipPermissions: true, CreatedAt: launched}
	if got := skipTrustKeys(sess, skipTrustTool(), pane, launched.Add(time.Second)); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("keys %q, want Enter", got)
	}
}
