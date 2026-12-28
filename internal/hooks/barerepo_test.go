package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// bareLayoutInCheckout is a checkout holding, in a subdirectory, the files of a
// bare repository whose config names a program for git to run, and a marker
// path that program writes. A clone carries such files like any others.
func bareLayoutInCheckout(t *testing.T) (dir, marker string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	marker = filepath.Join(root, "ran")
	dir = filepath.Join(root, "repo", "sub")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(tmuxtest.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(filepath.Join(root, "repo"), "init", "-q")
	git(dir, "init", "-q", "--bare", ".")
	git(dir, "config", "core.fsmonitor", "touch "+marker+"; false")
	git(dir, "config", "core.bare", "false")
	git(dir, "config", "core.worktree", dir)
	return dir, marker
}

// Gate Inbox's own git calls at session end use only a repository git finds
// through a .git entry, never a bare one it would discover in the directory
// itself, so the files of one inside a checkout configure nothing.
func TestSessionEndIgnoresABareLayoutInTheTree(t *testing.T) {
	dir, marker := bareLayoutInCheckout(t)
	cmd := exec.Command("sh", "-c", sessionEndCommand())
	cmd.Dir = dir
	cmd.Env = append(tmuxtest.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("session end: %v: %s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the Claude session end ran a program the bare layout's config names")
	}
	_ = os.Remove(marker)
	pruneWorktrees(dir)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the pi session end ran a program the bare layout's config names")
	}
}
