// Package claudetrust reads, never writes, the record Claude Code keeps of
// the folders whose trust dialog its user accepted, so settings a repository
// ships for itself can be held back until Claude Code itself trusts it.
package claudetrust

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/extension/gitroot"
)

// StatePath is the file Claude Code keeps its trust record in for a user
// whose home is home and whose Claude Code config directory is claudeHome:
// <claudeHome>/.claude.json when CLAUDE_CONFIG_DIR is set or claudeHome is
// not the default, ~/.claude.json otherwise. Claude Code moves the file
// whenever the variable is set, even to ~/.claude itself.
func StatePath(claudeHome, home string) string {
	moved := filepath.Clean(claudeHome) != filepath.Join(home, ".claude")
	if claudeHome != "" && (moved || strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")) != "") {
		return filepath.Join(claudeHome, ".claude.json")
	}
	return filepath.Join(home, ".claude.json")
}

// Folder reports whether Claude Code trusts dir by the record at statePath.
// A missing, unreadable or malformed record trusts nothing.
func Folder(statePath, dir string) bool {
	return strings.TrimSpace(dir) != "" && filepath.IsAbs(dir) && Trusts(statePath, dir)
}

// Trusts reads Claude Code's state file for a projects entry on one of
// candidates(dir) whose trust dialog has been accepted.
func Trusts(statePath, dir string) bool {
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
	for _, candidate := range candidates(dir) {
		if state.Projects[candidate].HasTrustDialogAccepted {
			return true
		}
	}
	return false
}

// candidates are the directories whose accepted trust Claude Code
// applies to a launch in dir: dir itself; each directory from dir up to the
// root of its git working tree, since Claude walks up that far and no
// further; and, for a linked worktree, the main checkout it was added from,
// which is the key Claude files a repository's project settings and trust
// under. Outside git only dir counts.
func candidates(dir string) []string {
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
	if main := MainCheckout(root); main != "" {
		candidates = append(candidates, main)
	}
	return candidates
}

// MainCheckout is the main working tree of the repository root belongs to,
// when root is a linked worktree of it, and empty otherwise. Only the plain
// layout is followed -- the shared git directory is <main>/.git and git
// agrees <main> is a working tree's root -- which is the one Claude Code maps
// a worktree back to; a bare repository, a submodule (whose git directory
// sits under its superproject's modules) or anything git will not confirm is
// no evidence.
//
// A .git file is a one-line claim any folder can make, an unpacked archive
// included, so root counts as linked only when the repository agrees: its
// git directory is <main>/.git/worktrees/<name>, and that entry's gitdir file
// names root's own .git file, a regular file and not a link to another's. A
// folder pointing at a checkout's .git, or at another worktree's entry, is no
// worktree of it.
func MainCheckout(root string) string {
	gitDir, common := gitDirs(root)
	if common == "" || filepath.Base(common) != ".git" {
		return ""
	}
	if filepath.Dir(gitDir) != filepath.Join(common, "worktrees") {
		return ""
	}
	// root's .git must be a file of its own: a link to a worktree's .git
	// file would otherwise resolve to the very path the entry names.
	own := filepath.Join(resolve(root), ".git")
	if info, err := os.Lstat(own); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	back, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil || resolveParent(strings.TrimSpace(string(back))) != own {
		return ""
	}
	main := filepath.Dir(common)
	top, err := gitroot.Toplevel(main, nil)
	if err != nil || top == "" {
		return ""
	}
	if resolve(top) != main {
		return ""
	}
	return main
}

// gitDirs is dir's own git directory and the one its worktrees share, both
// absolute and resolved, or empty when git cannot say.
func gitDirs(dir string) (gitDir, common string) {
	out, err := exec.Command("git", gitroot.Args("-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")...).Output()
	if err != nil {
		return "", ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return "", ""
	}
	return resolve(lines[0]), resolve(lines[1])
}

// resolveParent is path with the symlinks in its directory followed but not
// its last element, so a link there is compared as itself.
func resolveParent(path string) string {
	return filepath.Join(resolve(filepath.Dir(path)), filepath.Base(path))
}

// resolve is path cleaned, with its symlinks followed when it exists.
func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
