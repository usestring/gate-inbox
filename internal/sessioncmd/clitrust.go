package sessioncmd

import (
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/extension/gitroot"
	"github.com/usestring/gate-inbox/internal/claudetrust"
	"github.com/usestring/gate-inbox/internal/mcprelay"
)

// trustedByCLI reports whether the CLI behind trust_store has already
// accepted its first-run trust dialog for dir, so a pane opened there starts
// without one. What counts is what Claude Code itself reads (measured against
// 2.1.333): an entry for dir, for a directory between dir and the root of the
// git working tree it sits in, or for the main checkout of the repository
// when that working tree is a linked worktree. Nothing above the working
// tree counts, nor anything for a directory outside git. The CLIs'
// inheritance rules are undocumented and have changed (a submodule of a
// trusted repository asks again), and a wrong yes opens the pane on the very
// dialog the divert avoids, where a wrong no costs only the divert. A store
// it cannot read is a no.
var trustedByCLI = func(trustStore, dir string) bool {
	if strings.TrimSpace(trustStore) != "claude" || strings.TrimSpace(dir) == "" {
		return false
	}
	path, err := mcprelay.ClaudeStatePath()
	if err != nil {
		return false
	}
	return claudeTrusts(path, dir)
}

// trustedAncestor is the nearest directory above dir, inside the git working
// trees that hold it, that the CLI behind trustStore already trusts (see
// trustedByCLI), or empty when none does. A submodule of a new worktree is
// the usual case: Claude Code asks again for the submodule, but trusts the
// worktree around it through its main checkout. The walk stops where git
// does, so a trusted directory far above every repository, whose project
// settings have nothing to do with dir, never becomes the launch directory.
func trustedAncestor(trustStore, dir string) string {
	if strings.TrimSpace(trustStore) == "" || strings.TrimSpace(dir) == "" {
		return ""
	}
	current := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(current); err == nil {
		current = resolved
	}
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
		if root, err := gitroot.Toplevel(current, nil); err != nil || root == "" {
			return ""
		}
		if trustedByCLI(trustStore, current) {
			return current
		}
	}
}

// claudeTrusts and mainCheckout are claudetrust's, named here for the
// callers above.
var (
	claudeTrusts = claudetrust.Trusts
	mainCheckout = claudetrust.MainCheckout
)
