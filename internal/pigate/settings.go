package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/usestring/gate-inbox/internal/claudetrust"
)

// Source is one Claude Code settings file a pi session's calls are judged by.
type Source struct {
	// Label names the file in a decision's reason.
	Label string
	Path  string
	// Base is the directory a rule written as /path is read from.
	Base string
	// Managed marks the machine's managed settings, and Project the
	// repository's own files, which decide whose sandbox.excludedCommands
	// count (Load).
	Managed, Project bool
	// Untrusted marks a repository's own file in a folder Claude Code does
	// not trust yet: only its deny and ask rules count (Load).
	Untrusted bool
}

// Rules is one source's permission lists, and the commands its
// sandbox.excludedCommands runs outside the sandbox.
type Rules struct {
	Source           Source
	Allow, Deny, Ask []string
	Excluded         []string
}

// managedDir is where Claude Code reads the machine's managed settings.
func managedDir() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
}

// Sources is every settings file Claude Code would read for a session in
// cwd, as the operator decided pi inherits them: the machine's managed
// settings (the file and its drop-in directory), the user's, and the
// project's shared and local files, the project's marked Untrusted until
// Claude Code trusts cwd. Order does not decide anything, since
// deny beats ask beats allow whichever file holds them.
func Sources(claudeHome, home, cwd string) []Source {
	var out []Source
	managed := managedDir()
	out = append(out, Source{Label: "managed settings", Path: filepath.Join(managed, "managed-settings.json"), Base: managed, Managed: true})
	if drops, err := filepath.Glob(filepath.Join(managed, "managed-settings.d", "*.json")); err == nil {
		slices.Sort(drops)
		for _, p := range drops {
			out = append(out, Source{Label: "managed settings", Path: p, Base: managed, Managed: true})
		}
	}
	if claudeHome != "" {
		out = append(out, Source{Label: "user settings", Path: filepath.Join(claudeHome, "settings.json"), Base: home})
	}
	if cwd != "" && filepath.IsAbs(cwd) {
		shared := filepath.Join(cwd, ".claude", "settings.json")
		local := filepath.Join(cwd, ".claude", "settings.local.json")
		// The trust record is read only when there is a file it could
		// hold back: it runs git and parses a file that can run to
		// megabytes, on every call. With no file, untrusted costs nothing,
		// and one written after the check still counts as untrusted.
		untrusted := true
		if exists(shared) || exists(local) {
			untrusted = !claudetrust.Folder(claudetrust.StatePath(claudeHome, home), cwd)
		}
		out = append(out,
			Source{Label: "project settings", Path: shared, Base: cwd, Project: true, Untrusted: untrusted},
			Source{Label: "local project settings", Path: local, Base: cwd, Project: true, Untrusted: untrusted},
		)
	}
	return out
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Load reads each source's permission lists and sandbox.excludedCommands. A
// file that is missing or does not parse contributes nothing, as Claude Code
// skips it. When managed settings set sandbox.allowUnsandboxedCommands to
// false, the repository's own files exclude nothing, as Claude Code then
// reads exclusions only from the managed and user settings.
func Load(sources []Source) []Rules {
	var out []Rules
	strict := false
	for _, s := range sources {
		raw, err := os.ReadFile(s.Path)
		if err != nil {
			continue
		}
		var doc struct {
			Permissions struct {
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
				Ask   []string `json:"ask"`
			} `json:"permissions"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		// The sandbox block is read on its own, so a malformed one drops no
		// deny or ask rule from the same file.
		var box struct {
			Sandbox struct {
				AllowUnsandboxedCommands *bool    `json:"allowUnsandboxedCommands"`
				ExcludedCommands         []string `json:"excludedCommands"`
			} `json:"sandbox"`
		}
		if json.Unmarshal(raw, &box) != nil {
			box.Sandbox.ExcludedCommands = nil
		}
		if off := box.Sandbox.AllowUnsandboxedCommands; s.Managed && off != nil && !*off {
			strict = true
		}
		p := doc.Permissions
		// A folder Claude Code has not trusted may tighten the gate, never
		// loosen it.
		if s.Untrusted {
			p.Allow, box.Sandbox.ExcludedCommands = nil, nil
		}
		if len(p.Allow)+len(p.Deny)+len(p.Ask)+len(box.Sandbox.ExcludedCommands) == 0 {
			continue
		}
		out = append(out, Rules{Source: s, Allow: p.Allow, Deny: p.Deny, Ask: p.Ask, Excluded: box.Sandbox.ExcludedCommands})
	}
	if strict {
		for i := range out {
			if out[i].Source.Project {
				out[i].Excluded = nil
			}
		}
	}
	return out
}
