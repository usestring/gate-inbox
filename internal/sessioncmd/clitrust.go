package sessioncmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/extension/gitroot"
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

// claudeTrusts reads Claude Code's state file for a projects entry on one of
// trustCandidates(dir) whose trust dialog has been accepted.
func claudeTrusts(statePath, dir string) bool {
	raw, err := os.ReadFile(statePath)
	if err != nil {
		return false
	}
	var state struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return false
	}
	for _, candidate := range trustCandidates(dir) {
		if state.Projects[candidate].HasTrustDialogAccepted {
			return true
		}
	}
	return false
}

// trustCandidates are the directories whose accepted trust Claude Code
// applies to a launch in dir: dir itself; each directory from dir up to the
// root of its git working tree, since Claude walks up that far and no
// further; and, for a linked worktree, the main checkout it was added from,
// which is the key Claude files a repository's project settings and trust
// under. Outside git only dir counts.
func trustCandidates(dir string) []string {
	candidates := []string{filepath.Clean(dir)}
	root, err := gitroot.Toplevel(dir, nil)
	if err != nil || root == "" {
		return candidates
	}
	root = filepath.Clean(root)
	// git answers with the resolved toplevel, so the walk runs over the
	// resolved dir too or a symlinked path would never meet it.
	current := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(current); err == nil {
		current = resolved
	}
	for gitroot.Within(current, root) {
		candidates = append(candidates, current)
		if current == root {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	candidates = append(candidates, root)
	if main := mainCheckout(root); main != "" {
		candidates = append(candidates, main)
	}
	return candidates
}

// mainCheckout is the main working tree of the repository root belongs to,
// when root is a linked worktree of it, and empty otherwise. Only the plain
// layout is followed -- the shared git directory is <main>/.git and git
// agrees <main> is a working tree's root -- which is the one Claude Code maps
// a worktree back to; a bare repository, a submodule (whose git directory
// sits under its superproject's modules) or anything git will not confirm is
// no evidence.
func mainCheckout(root string) string {
	common := gitCommonDir(root)
	if common == "" || filepath.Base(common) != ".git" {
		return ""
	}
	main := filepath.Dir(common)
	top, err := gitroot.Toplevel(main, nil)
	if err != nil || top == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	if filepath.Clean(top) != main {
		return ""
	}
	return main
}
