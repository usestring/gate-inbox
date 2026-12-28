package launch

import (
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// A status line an extension gives a claude launch goes into the session's
// own settings file, never its environment. A relaunch that gives none takes
// it out again, and a file left with nothing else in it is removed so the
// session goes back to the shared one.
func TestContributedStatusLineRidesTheSessionsOwnSettings(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	const id = "abcd1234"
	path := manager.SessionSettingsPath(id)
	given := map[string]string{extension.ClaudeStatusLineEnv: "bash '/x/status line.sh'"}

	command, env, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, given)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, path) {
		t.Fatalf("launch %q does not carry the session's own settings %s", command, path)
	}
	if _, set := env[extension.ClaudeStatusLineEnv]; set {
		t.Fatal("the status line was exported into the session's environment")
	}
	if got, err := manager.SessionStatusLine(id); err != nil || got != "bash '/x/status line.sh'" {
		t.Fatalf("session status line = %q, %v", got, err)
	}

	// A grant written mid-session keeps the status line the launch carried.
	if _, err := manager.WriteSessionSettings(id, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := manager.SessionStatusLine(id); got == "" {
		t.Fatal("rewriting the session's grants dropped its status line")
	}

	// A revive after the extension stopped giving one drops it.
	command, _, err = Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(command, path) {
		t.Fatalf("relaunch without a status line %q still carries the session's own settings", command)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("session settings with nothing left in them were kept: %v", err)
	}
}

// Dropping the status line keeps everything else the session's file carries.
func TestDroppingTheStatusLineKeepsOtherOverrides(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude, SkipPermissionsFlag: "--dangerously-skip-permissions"}
	const id = "abcd1234"
	given := map[string]string{extension.ClaudeStatusLineEnv: "line"}
	if _, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", true, given); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", true, map[string]string{extension.ClaudeStatusLineEnv: ""}); err != nil {
		t.Fatal(err)
	}
	if got, _ := manager.SessionStatusLine(id); got != "" {
		t.Fatalf("an empty status line kept %q", got)
	}
	if !consentIn(t, manager.SessionSettingsPath(id)) {
		t.Fatal("dropping the status line dropped the session's bypass consent")
	}
}

// Only a claude launch reads it. Any other tool's launch writes no settings
// file and does not pass the variable on either.
func TestStatusLineIsClaudeOnly(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	given := map[string]string{extension.ClaudeStatusLineEnv: "line"}
	for name, tool := range map[string]config.Tool{
		"codex":    {Command: "cat", MCP: "codex", SessionStore: "codex"},
		"opencode": {Command: "cat", MCP: "opencode"},
	} {
		const id = "abcd1234"
		_, env, err := Environment(manager, name, tool, tool.Command, id, "", "", "", false, given)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, set := env[extension.ClaudeStatusLineEnv]; set {
			t.Fatalf("%s: the status line was exported into the environment", name)
		}
		if _, err := os.Stat(manager.SessionSettingsPath(id)); !os.IsNotExist(err) {
			t.Fatalf("%s: launch wrote a claude settings file: %v", name, err)
		}
	}
}

// A session launched from inside one that has a status line does not inherit
// it: only what an extension gives this launch counts.
func TestStatusLineIsNotInherited(t *testing.T) {
	t.Setenv(extension.ClaudeStatusLineEnv, "inherited")
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	const id = "abcd1234"
	_, env, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, set := env[extension.ClaudeStatusLineEnv]; set {
		t.Fatal("an inherited status line was passed on")
	}
	if got, _ := manager.SessionStatusLine(id); got != "" {
		t.Fatalf("an inherited status line was applied: %q", got)
	}
}

// The dry run names the file a launch would carry and writes none.
func TestComposeShowsTheStatusLineFileWithoutWritingIt(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	const id = "abcd1234"
	command, _, err := Compose(manager, "claude", tool, tool.Command, id, "", "", "", false, map[string]string{extension.ClaudeStatusLineEnv: "line"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, manager.SessionSettingsPath(id)) {
		t.Fatalf("dry run %q does not name the session's own settings", command)
	}
	if _, err := os.Stat(manager.SessionSettingsPath(id)); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote the session's settings: %v", err)
	}
}
