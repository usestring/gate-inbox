package readyagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
)

// Preview composes, without writing anything, the command and environment
// a launch of spec under id starts with: baseCommand is launch.AssembleAs's
// for the Prepared tool, and contributed the extensions' environment for
// the launch. The warmer and the claim both call it with their own inputs,
// and the fingerprints of the two answers decide the claim.
func Preview(manager *hooks.Manager, toolName string, tool config.Tool, baseCommand string, spec Spec, id string, contributed map[string]string) (string, map[string]string, error) {
	command := launch.WithEffort(toolName, tool, baseCommand, spec.Effort)
	command, err := launch.WithSkipPermissions(toolName, tool, command, spec.Dir, spec.Skip)
	if err != nil {
		return "", nil, err
	}
	return launch.Compose(manager, toolName, tool, command, id, spec.Model, spec.Account, "", spec.Skip, contributed)
}

// Fingerprint digests everything a launch is fixed to at start: the tool's
// configuration, the spec, the composed command and environment (account
// token included, hashed and never kept), and context, the digest of what
// the agent reads from disk as it starts (Context). Two launches with the
// same fingerprint start the same agent.
func Fingerprint(toolName string, tool config.Tool, spec Spec, command string, env map[string]string, context string) string {
	h := sha256.New()
	field := func(name, value string) {
		fmt.Fprintf(h, "%s=%d:%s\n", name, len(value), value)
	}
	field("tool", toolName)
	toolJSON, err := json.Marshal(tool)
	if err != nil {
		toolJSON = fmt.Appendf(nil, "%#v", tool)
	}
	field("config", string(toolJSON))
	specJSON, _ := json.Marshal(spec)
	field("spec", string(specJSON))
	field("command", command)
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		field("env:"+key, env[key])
	}
	field("context", context)
	return hex.EncodeToString(h.Sum(nil))
}

// launchSetting reports whether a board-wide stored setting is an
// operator's choice a launch or the agent's MCP server can read: the
// experiments and the account routing. The rest of the table is the board's
// own bookkeeping (a poller heartbeat, pane sizes, parked and hibernated
// lists), which changes every few seconds without changing what an agent
// starts with.
func launchSetting(key string) bool {
	switch key {
	case "account_routing", "default_account", "review_difficulty_filter":
		return true
	}
	return strings.HasPrefix(key, "experimental_")
}

// ContextInputs is what Context reads beyond the files it stats.
type ContextInputs struct {
	// Config is the board's loaded configuration, and ConfigDir its
	// directory, whose config.toml the agent's hooks and MCP server read
	// afresh when they start.
	Config    config.Config
	ConfigDir string
	// Settings is the board-wide stored settings (store.LaunchSettings).
	// Only the operator's choices among them count (launchSetting).
	Settings map[string]string
	// CLI is the CLI binary the composed command runs (CLIOf).
	CLI string
	// Home is the operator's home directory.
	Home string
	// Now dates the context: an agent tells its model the day it started.
	Now time.Time
}

// Context digests what an agent reads from disk as it starts, beyond its
// command and environment: the board's configuration and settings, the
// board and CLI binaries, the instruction, settings, MCP and skill files the
// CLI loads from the operator's home and from the launch directory up, the
// repository's checked-out commit and index, and the date. Files are
// compared by size and modification time, which a write changes. A change
// in any of them means an agent started before it would not start the same
// today, so the launch starts its own.
func Context(spec Spec, in ContextInputs) string {
	h := sha256.New()
	line := func(parts ...string) {
		fmt.Fprintln(h, strings.Join(parts, "\x00"))
	}
	cfgJSON, _ := json.Marshal(in.Config)
	line("cfg", string(cfgJSON))
	line("config.toml", fileDigest(filepath.Join(in.ConfigDir, "config.toml")))
	keys := make([]string, 0, len(in.Settings))
	for key := range in.Settings {
		if launchSetting(key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		line("setting", key, in.Settings[key])
	}
	line("exe", stamp(launch.Executable()))
	line("cli", stamp(in.CLI))
	for _, path := range watched(spec, in.Home) {
		line("file", path, treeStamp(path))
	}
	gitDir := findGitDir(spec.Dir)
	if gitDir != "" {
		head, _ := os.ReadFile(filepath.Join(gitDir, "HEAD"))
		line("git-head", strings.TrimSpace(string(head)))
		if ref, ok := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: "); ok {
			target, _ := os.ReadFile(filepath.Join(gitDir, ref))
			line("git-ref", strings.TrimSpace(string(target)))
			line("git-packed", stamp(filepath.Join(gitDir, "packed-refs")))
		}
		line("git-index", stamp(filepath.Join(gitDir, "index")))
	}
	line("date", in.Now.Local().Format(time.DateOnly))
	return hex.EncodeToString(h.Sum(nil))
}

// watched is the files and directories a CLI reads as it starts, in a fixed
// order. Directories are stamped too: adding or removing an entry in one
// changes its modification time.
func watched(spec Spec, home string) []string {
	var paths []string
	add := func(base string, names ...string) {
		for _, name := range names {
			paths = append(paths, filepath.Join(base, name))
		}
	}
	switch spec.Kind {
	case ToolClaude:
		add(filepath.Join(home, ".claude"), "settings.json", "settings.local.json", "CLAUDE.md",
			"agents", "commands", "skills", "output-styles", "rules", filepath.Join("plugins", "installed_plugins.json"))
		add("/Library/Application Support/ClaudeCode", "managed-settings.json", "managed-settings.d", "managed-mcp.json")
		add("/etc/claude-code", "managed-settings.json", "managed-mcp.json")
		for _, dir := range upward(spec.Dir, home) {
			add(dir, "CLAUDE.md", "CLAUDE.local.md", ".mcp.json",
				filepath.Join(".claude", "settings.json"), filepath.Join(".claude", "settings.local.json"),
				filepath.Join(".claude", "agents"), filepath.Join(".claude", "commands"),
				filepath.Join(".claude", "skills"), filepath.Join(".claude", "rules"))
		}
	case ToolCodex:
		codexHome := os.Getenv("CODEX_HOME")
		if codexHome == "" {
			codexHome = filepath.Join(home, ".codex")
		}
		add(codexHome, "config.toml", "AGENTS.md", "AGENTS.override.md", "skills", "prompts", "hooks.json", "rules")
		for _, dir := range upward(spec.Dir, home) {
			add(dir, "AGENTS.md", "AGENTS.override.md", filepath.Join(".codex", "config.toml"),
				filepath.Join(".agents", "skills"), filepath.Join(".codex", "skills"))
		}
	}
	return paths
}

// upward is dir and each parent above it, stopping after home or the root.
func upward(dir, home string) []string {
	dir = filepath.Clean(dir)
	var dirs []string
	for range 64 {
		dirs = append(dirs, dir)
		parent := filepath.Dir(dir)
		if dir == home || parent == dir {
			break
		}
		dir = parent
	}
	return dirs
}

// findGitDir is the git directory of the repository dir is in, following a
// worktree's or submodule's .git file to it; "" outside one.
func findGitDir(dir string) string {
	for _, d := range upward(dir, "") {
		dotGit := filepath.Join(d, ".git")
		info, err := os.Stat(dotGit)
		if err != nil {
			continue
		}
		if info.IsDir() {
			return dotGit
		}
		data, err := os.ReadFile(dotGit)
		if err != nil {
			return ""
		}
		target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
		if !ok {
			return ""
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(d, target)
		}
		return target
	}
	return ""
}

// stamp is a file's identity for the digest: absent, or its size and
// modification time.
func stamp(path string) string {
	if path == "" {
		return "-"
	}
	info, err := os.Stat(path)
	if err != nil {
		return "absent"
	}
	return fmt.Sprintf("%d:%d:%s", info.Size(), info.ModTime().UnixNano(), info.Mode())
}

// treeMaxEntries and treeMaxDepth bound treeStamp's walk, so a huge skills
// tree costs a fixed amount on every warmer pass. Past them the entries go
// unchecked.
const (
	treeMaxEntries = 4000
	treeMaxDepth   = 6
)

// treeStamp is stamp for a file, and for a directory the stamp of every
// entry under it, so editing a file inside one counts as a change: a
// directory's own time moves only when an entry is added or removed.
func treeStamp(root string) string {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return stamp(root)
	}
	h := sha256.New()
	entries := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			fmt.Fprintf(h, "%s\x00unreadable\n", path)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() && rel != "." && strings.Count(rel, string(filepath.Separator)) >= treeMaxDepth {
			return filepath.SkipDir
		}
		entries++
		if entries > treeMaxEntries {
			fmt.Fprintln(h, "truncated")
			return filepath.SkipAll
		}
		// stamp follows a symlinked skill to what it points at.
		fmt.Fprintf(h, "%s\x00%s\n", rel, stamp(path))
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}

// fileDigest hashes a small file's bytes.
func fileDigest(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "absent"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, 4<<20)); err != nil {
		return "unreadable"
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CLIOf resolves the CLI a composed command runs: its first word that
// names an executable on PATH or by path, skipping environment assignments
// and wrappers the board writes ahead of it.
func CLIOf(command string) string {
	for _, word := range strings.Fields(command) {
		word = strings.Trim(word, `'"`)
		if word == "" || strings.Contains(word, "=") || word == "exec" || word == "env" {
			continue
		}
		if path, err := exec.LookPath(word); err == nil {
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				return resolved
			}
			return path
		}
		return ""
	}
	return ""
}
