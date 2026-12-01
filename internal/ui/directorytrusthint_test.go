package ui

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/store"
)

// A relayed add-directory dialog tells the parent to respawn the child in
// that directory rather than ask its user how to start it; other dialogs
// carry no such line.
func TestARelayedDirectoryTrustDialogHintsAtARespawn(t *testing.T) {
	sess := store.Session{ID: "c1", Name: "worker"}
	choices := []dialog.ScreenChoice{{Label: "Yes, add it"}, {Label: "No, leave it out", Cursor: true}}
	added := dialog.Screen{Kind: dialog.ScreenOther, Lines: []string{"Adding a new directory:", "/home/user/repo/worktrees/feature",
		"Is this a directory you created or one you trust?", "Yes, add it", "No, leave it out"}, Choices: choices}
	got := childScreenMessage(sess, added, "claude")
	if !strings.Contains(got, "create_session it again with that directory as directory") {
		t.Fatalf("no respawn hint on an add-directory relay: %q", got)
	}
	other := dialog.Screen{Kind: dialog.ScreenPermission, Lines: []string{"Bash command", "ls", "Do you want to proceed?", "Yes", "No"},
		Choices: []dialog.ScreenChoice{{Label: "Yes", Cursor: true}, {Label: "No"}}}
	if got := childScreenMessage(sess, other, "claude"); strings.Contains(got, "create_session it again") {
		t.Fatalf("a permission relay carried the respawn hint: %q", got)
	}
}
