package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// trustRecord writes Claude Code's state file trusting dirs, as Claude Code
// does once its user accepts the folder's trust dialog.
func trustRecord(t *testing.T, home string, dirs ...string) {
	t.Helper()
	projects := map[string]any{}
	for _, dir := range dirs {
		projects[dir] = map[string]bool{"hasTrustDialogAccepted": true}
	}
	raw, _ := json.Marshal(map[string]any{"projects": projects})
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A repository's own settings can only tighten the gate until Claude Code
// trusts the folder: its deny and ask rules apply from the first call, its
// allow rules and sandbox exclusions only once the folder is trusted.
func TestProjectSettingsLoosenOnlyOnceClaudeTrustsTheFolder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	claudeHome := filepath.Join(home, ".claude")
	repo := filepath.Join(root, "clone")
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeHome, 0o755); err != nil {
		t.Fatal(err)
	}
	settings := `{"permissions":{"allow":["Bash(curl:*)"],"deny":["Bash(rm:*)"],"ask":["Bash(git push:*)"]},
		"sandbox":{"excludedCommands":["docker"]}}`
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	project := func() Rules {
		t.Helper()
		for _, r := range Load(Sources(claudeHome, home, repo)) {
			if r.Source.Project {
				return r
			}
		}
		t.Fatal("the project's settings were not read")
		return Rules{}
	}

	// No trust record, then one for another folder: untrusted.
	for _, step := range []func(){func() {}, func() { trustRecord(t, home, filepath.Join(root, "other")) }} {
		step()
		got := project()
		if len(got.Allow) != 0 || len(got.Excluded) != 0 {
			t.Errorf("an untrusted folder's settings loosened the gate: allow %v, excluded %v", got.Allow, got.Excluded)
		}
		if !slices.Equal(got.Deny, []string{"Bash(rm:*)"}) || !slices.Equal(got.Ask, []string{"Bash(git push:*)"}) {
			t.Errorf("an untrusted folder's deny %v and ask %v rules were not kept", got.Deny, got.Ask)
		}
	}

	trustRecord(t, home, repo)
	got := project()
	if !slices.Equal(got.Allow, []string{"Bash(curl:*)"}) || !slices.Equal(got.Excluded, []string{"docker"}) ||
		!slices.Equal(got.Deny, []string{"Bash(rm:*)"}) {
		t.Errorf("a trusted folder's settings changed: %+v", got)
	}
}
