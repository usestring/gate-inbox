package launch

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/extension/gitroot"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// withTrustedDir is command with the launch's own directory marked trusted
// for that launch, for a tool marked skip_permissions_trusts_dir.
//
// codex-cli 0.169 opens a launch in a directory it has no trust record for on
// "Folder access / Trust this folder?", whatever its bypass flags, and keys
// that record on the git root a linked worktree maps back to (its main
// checkout) or the directory itself outside git. Measured: a config override
// of the whole table, -c 'projects={"<dir>"={trust_level="trusted"}}', gets
// such a launch to its composer and writes nothing to config.toml; the dotted
// form, -c 'projects."<dir>".trust_level=...', does not, because codex splits
// the key on every dot, the ones inside the path included.
//
// The override replaces the projects table for this launch only, so it names
// every key codex may look this directory up under: the directory, its git
// working tree root, and that tree's main checkout when it is a linked
// worktree. Nothing outside this launch's own directory is trusted, and other
// projects' records are only out of sight for a launch that does not use them.
//
// agy 1.5.24 stops a launch into a directory it has no record for on "Do you
// trust the contents of this project?", --dangerously-skip-permissions or
// not. Measured: --settings '{"trustedWorkspaces":["<dir>"]}' opens such a
// launch at its composer and leaves settings.json as it was (the flag's
// settings are "for this session only, never saved").
func withTrustedDir(tool config.Tool, command, dir string) string {
	dir = strings.TrimSpace(dir)
	if !tool.SkipPermissionsTrustsDir || dir == "" {
		return command
	}
	var keys []string
	seen := map[string]bool{}
	for _, candidate := range trustKeys(dir) {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		keys = append(keys, candidate)
	}
	if runsAgy(tool) {
		settings, err := json.Marshal(map[string][]string{"trustedWorkspaces": keys})
		if err != nil {
			return command
		}
		return command + " --settings " + tmux.ShellQuote(string(settings))
	}
	entries := make([]string, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, tomlString(key)+`={trust_level="trusted"}`)
	}
	return command + " -c " + tmux.ShellQuote("projects={"+strings.Join(entries, ",")+"}")
}

// runsAgy reports whether the tool's command is Google's Antigravity CLI,
// whose per-launch settings override is JSON rather than codex's TOML.
func runsAgy(tool config.Tool) bool {
	fields := strings.Fields(tool.Command)
	return len(fields) > 0 && filepath.Base(fields[0]) == "agy"
}

// trustKeys are the directories codex may file dir's trust under, resolved
// the way codex resolves them.
func trustKeys(dir string) []string {
	resolve := func(path string) string {
		clean := filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			return resolved
		}
		return clean
	}
	keys := []string{resolve(dir)}
	root, err := gitroot.Toplevel(dir, nil)
	if err != nil || root == "" {
		return keys
	}
	keys = append(keys, resolve(root))
	out, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return keys
	}
	common := resolve(strings.TrimSpace(string(out)))
	if filepath.Base(common) == ".git" {
		keys = append(keys, filepath.Dir(common))
	}
	return keys
}

// tomlString is s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
