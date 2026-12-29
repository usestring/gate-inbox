package launch

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// withoutScrollEnv keeps a value the test's own shell exports out of the
// launch's inherited environment.
func withoutScrollEnv(t *testing.T) {
	t.Helper()
	t.Setenv(hooks.HorizontalScrollEnv, "")
	os.Unsetenv(hooks.HorizontalScrollEnv)
}

func scrollEnvIn(t *testing.T, path string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	value, set := settings.Env[hooks.HorizontalScrollEnv]
	return value, set
}

// launchedSettings is the --settings file a launch command carries.
func launchedSettings(t *testing.T, command string) string {
	t.Helper()
	_, after, found := strings.Cut(command, "--settings ")
	if !found {
		t.Fatalf("launch %q carries no --settings", command)
	}
	return strings.Trim(strings.Fields(after)[0], "'")
}

// Every claude launch wraps wide output by default: one on the shared file,
// and one whose own file a status line made.
func TestClaudeLaunchesWrapWideOutputByDefault(t *testing.T) {
	withoutScrollEnv(t)
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	for _, given := range []map[string]string{nil, {extension.ClaudeStatusLineEnv: "line"}} {
		const id = "abcd1234"
		command, env, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, given)
		if err != nil {
			t.Fatal(err)
		}
		path := launchedSettings(t, command)
		if own := path == manager.SessionSettingsPath(id); own != (given != nil) {
			t.Fatalf("launch with %v carries %s", given, path)
		}
		if value, _ := scrollEnvIn(t, path); value != "0" {
			t.Fatalf("launch with %v: %s sets %s = %q, want \"0\"", given, path, hooks.HorizontalScrollEnv, value)
		}
		if _, set := env[hooks.HorizontalScrollEnv]; set {
			t.Fatal("the scroll default went into the process environment, under the operator's settings.json")
		}
	}
}

// horizontal_scroll = true launches on a file of the session's own with no
// scroll variable in it, and setting it back puts the session on the shared
// file again.
func TestHorizontalScrollOptOut(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude, HorizontalScroll: true}
	const id = "abcd1234"
	path := manager.SessionSettingsPath(id)

	// A dry run names the file it would launch on without writing it.
	planned, _, err := Compose(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if launchedSettings(t, planned) != path {
		t.Fatalf("dry run %q does not name the session's own file", planned)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote the session's file: %v", err)
	}

	command, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if launchedSettings(t, command) != path {
		t.Fatalf("opted-out launch %q is not on the session's own file", command)
	}
	if value, set := scrollEnvIn(t, path); set {
		t.Fatalf("opted-out file sets %s = %q", hooks.HorizontalScrollEnv, value)
	}

	tool.HorizontalScroll = false
	command, _, err = Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if launchedSettings(t, command) != manager.SettingsPath() {
		t.Fatalf("opted back in, launch %q is not on the shared file", command)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("opted back in, the session's file stayed: %v", err)
	}
}

// Other CLIs carry no claude settings file, so the default never reaches them.
func TestHorizontalScrollIsClaudeOnly(t *testing.T) {
	withoutScrollEnv(t)
	manager := hooks.NewManager(t.TempDir())
	for name, tool := range map[string]config.Tool{
		"codex":    {Command: "cat", MCP: "codex", SessionStore: "codex"},
		"opencode": {Command: "cat", MCP: "opencode"},
	} {
		const id = "abcd1234"
		command, env, err := Environment(manager, name, tool, tool.Command, id, "", "", "", false, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(command, "--settings") || env[hooks.HorizontalScrollEnv] != "" {
			t.Fatalf("%s: launch %q carries the claude scroll default", name, command)
		}
		if _, err := os.Stat(manager.SessionSettingsPath(id)); !os.IsNotExist(err) {
			t.Fatalf("%s: launch wrote a claude settings file: %v", name, err)
		}
	}
}
