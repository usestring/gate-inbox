package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/extension/all"
)

// With [naming] ask off, whether by default or set explicitly, no server
// block any CLI connects to carries the naming section, and neither do the
// instructions pi and an adopted claude are handed in its place.
func TestNoServerInstructionsAskForANameWithAskOff(t *testing.T) {
	for _, config := range []string{"", "[naming]\nask = false\n"} {
		dir := t.TempDir()
		if config != "" {
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		texts := map[string]string{
			"pi":             PiInstructions(dir),
			"claude adopted": AdoptedInstructions(),
		}
		for _, style := range []string{"", "claude", "codex", "opencode", "pi", "antigravity"} {
			texts["server for "+style] = connectServer(t, NewServer(dir, "abc123", "test", all.Extensions(), style)).InitializeResult().Instructions
			texts["core profile for "+style] = connectServer(t, NewProfileServer(dir, "abc123", "test", nil, style, ProfileCore)).InitializeResult().Instructions
		}
		for where, text := range texts {
			for _, ask := range []string{"# Session naming", "name it once"} {
				if strings.Contains(text, ask) {
					t.Errorf("config %q: %s carries naming text %q:\n%s", config, where, ask, text)
				}
			}
		}
	}
}
