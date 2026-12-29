package claudemcp

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

// A repository's .mcp.json servers start only in a folder Claude Code
// trusts, however they were approved; the user's own servers start anywhere.
func TestReadStartsAProjectsServersOnlyInATrustedFolder(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	write(t, filepath.Join(dir, ".claude", "settings.json"), `{"enableAllProjectMcpServers": true}`)
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": {"repo": {"command": "r"}}}`)
	state := func(trusted bool) {
		raw, _ := json.Marshal(map[string]any{
			"mcpServers": map[string]any{"mine": map[string]string{"command": "m"}},
			"projects":   map[string]any{dir: map[string]any{"hasTrustDialogAccepted": trusted, "enabledMcpjsonServers": []string{"repo"}}},
		})
		write(t, filepath.Join(home, ".claude.json"), string(raw))
	}

	state(false)
	got, err := Read(home, dir, nil, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"mine"}; !slices.Equal(names(got), want) {
		t.Errorf("untrusted: servers = %v, want %v", names(got), want)
	}

	state(true)
	if got, _ = Read(home, dir, nil, noEnv); !slices.Equal(names(got), []string{"mine", "repo"}) {
		t.Errorf("trusted: servers = %v, want [mine repo]", names(got))
	}
}
