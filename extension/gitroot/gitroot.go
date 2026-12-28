// Package gitroot answers where a directory sits: the outermost working tree
// it belongs to, walking out of nested submodules, and whether it lies inside
// a given root.
package gitroot

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Runner runs git in dir and returns its trimmed standard output. A caller
// with its own git wrapper -- traced, or on a pinned binary -- passes it; nil
// runs the git on PATH with a timeout.
type Runner func(dir string, args ...string) (string, error)

// Superproject is the outermost working tree containing dir: the
// superproject when dir is inside a submodule, and the repository root
// otherwise. A linked worktree is its own superproject, not the checkout it
// was created from.
//
// It exists because a repository's own boundary is not where a person keeps
// things. Work spanning a submodule is done from the superproject, and the
// files that belong to the task as a whole -- notes, plans, a brief
// -- sit at its root, above the submodule the editing happens in.
func Superproject(dir string, run Runner) (string, error) {
	if run == nil {
		run = execGit
	}
	// The flag prints nothing and succeeds when dir is not in a submodule,
	// which is why an empty result ends the walk rather than erroring. It
	// names the immediate parent, so nested submodules take a hop each; the
	// bound is there because this is a loop over an answer git gives us.
	current := dir
	for range maxSubmoduleDepth {
		super, err := run(current, "rev-parse", "--show-superproject-working-tree")
		if err != nil || super == "" {
			break
		}
		current = super
	}
	return run(current, "rev-parse", "--show-toplevel")
}

// Toplevel is the root of the working tree dir is in: the submodule itself
// when dir is inside one, unlike Superproject.
func Toplevel(dir string, run Runner) (string, error) {
	if run == nil {
		run = execGit
	}
	return run(dir, "rev-parse", "--show-toplevel")
}

// Args leads a git command Gate Inbox runs itself with SafeBare. Such a
// command runs in a directory an agent or a repository chose, and without the
// option git takes a directory holding a bare repository's files for a
// repository and reads its config, which can name programs to run. A
// checkout can carry those files like any others. With it, git uses only a
// repository it reaches through a .git entry; worktrees and submodules,
// which have one, work as before.
func Args(args ...string) []string {
	return append([]string{"-c", SafeBare}, args...)
}

// SafeBare is the option Args leads with, for a git command line spelled as
// text.
const SafeBare = "safe.bareRepository=explicit"

// maxSubmoduleDepth bounds the walk out of nested submodules. Real repositories
// rarely nest more than two deep; the rest is headroom, and the bound is what keeps a
// surprising git answer from becoming a loop.
const maxSubmoduleDepth = 8

// gitTimeout bounds one git call: git on a wedged network filesystem is the
// one way this lookup can hang.
const gitTimeout = 10 * time.Second

func execGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", Args(args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Within reports whether dir is root or lies beneath it, by path alone:
// neither is resolved against the filesystem, so a symlink counts where it
// sits, not where it points.
func Within(dir, root string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
