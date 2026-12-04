package ui

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/store"
)

const respawnHint = "create_session it again with that directory as directory"

func addDirectoryScreen(dir string) dialog.Screen {
	return dialog.Screen{Kind: dialog.ScreenOther, Lines: []string{"Adding a new directory:", dir,
		"Is this a directory you created or one you trust?", "Yes, add it", "No, leave it out"},
		Choices: []dialog.ScreenChoice{{Label: "Yes, add it"}, {Label: "No, leave it out", Cursor: true}}}
}

// A relayed add-directory dialog tells the parent to respawn the child in
// that directory, rather than ask its user, when that spawn would open there;
// other dialogs carry no such line.
func TestARelayedDirectoryTrustDialogHintsAtARespawnThatOpensInPlace(t *testing.T) {
	sess := store.Session{ID: "c1", Name: "worker"}
	const dir = "/home/user/repo/worktrees/feature"
	var asked string
	opens := func(d string) (bool, bool) { asked = d; return true, true }
	got := childScreenMessage(sess, addDirectoryScreen(dir), "claude", opens)
	if !strings.Contains(got, respawnHint) {
		t.Fatalf("no respawn hint on an add-directory relay: %q", got)
	}
	if asked != dir {
		t.Fatalf("respawn checked %q, want the dialog's %q", asked, dir)
	}
	other := dialog.Screen{Kind: dialog.ScreenPermission, Lines: []string{"Bash command", "ls", "Do you want to proceed?", "Yes", "No"},
		Choices: []dialog.ScreenChoice{{Label: "Yes", Cursor: true}, {Label: "No"}}}
	if got := childScreenMessage(sess, other, "claude", opens); strings.Contains(got, "create_session") {
		t.Fatalf("a permission relay carried the respawn hint: %q", got)
	}
}

// When a spawn into the dialog's directory would be diverted to the parent's
// launch directory -- a fresh clone of another repository the CLI does not
// trust -- a respawn shows the same dialog again, so the relay says to put it
// to the user and how to avoid it next time.
func TestARelayedDirectoryTrustDialogSaysARespawnWillNotHelpWhenItWouldBeDiverted(t *testing.T) {
	sess := store.Session{ID: "c1", Name: "worker"}
	const dir = "/home/user/other-repo"
	got := childScreenMessage(sess, addDirectoryScreen(dir), "claude", func(string) (bool, bool) { return false, true })
	if strings.Contains(got, respawnHint) {
		t.Fatalf("a diverted respawn was still advised: %q", got)
	}
	for _, want := range []string{"Do not kill_session and create_session it again", dir, "Relay it to your user", "git worktree add"} {
		if !strings.Contains(got, want) {
			t.Fatalf("relay lacks %q: %q", want, got)
		}
	}
	// Without a way to tell -- no check, or a path that names no directory
	// here -- the relay states the condition instead of either verdict.
	for _, respawn := range []respawnCheck{nil, func(string) (bool, bool) { return false, false }} {
		got = childScreenMessage(sess, addDirectoryScreen(dir), "claude", respawn)
		if strings.Contains(got, respawnHint) || strings.Contains(got, "Do not kill_session") ||
			!strings.Contains(got, "only if that directory is inside") {
			t.Fatalf("an unjudged relay did not state the condition: %q", got)
		}
	}
}
