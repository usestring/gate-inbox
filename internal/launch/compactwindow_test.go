package launch

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// A claude session the board has not sized yet launches on
// default_compact_window, in its own settings file, rather than on the CLI's
// own window until its first restart. A window already written, a tier's,
// is kept.
func TestALaunchStartsOnTheDefaultCompactWindow(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude, DefaultCompactWindow: 400000}
	const id = "abcd1234"

	command, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, manager.SessionSettingsPath(id)) {
		t.Fatalf("launch %q does not carry the session's own settings", command)
	}
	if got, _ := manager.SessionCompactWindow(id); got != 400000 {
		t.Fatalf("launch window = %d, want 400000", got)
	}
	if got, ok := manager.LaunchedCompactWindow(id); !ok || got != 400000 {
		t.Fatalf("recorded launch window = %d (%v), want 400000", got, ok)
	}

	if err := manager.SetSessionCompactWindow(id, 750000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := manager.SessionCompactWindow(id); got != 750000 {
		t.Fatalf("relaunch window = %d, want the tier's 750000 kept", got)
	}
}

// A launch writes autoCompactEnabled beside the window, brings a file
// written before the key in step, and takes the key out when the tool opts
// out, keeping the window.
func TestALaunchKeepsAutoCompactEnabledWithTheWindow(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude, DefaultCompactWindow: 400000}
	const id = "abcd1234"
	launch := func(step string, tool config.Tool, wantWindow int, wantEnabled bool) {
		t.Helper()
		if _, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil); err != nil {
			t.Fatal(err)
		}
		if window, enabled, err := manager.SessionAutoCompact(id); err != nil || window != wantWindow || enabled != wantEnabled {
			t.Fatalf("%s: window %d, autoCompactEnabled %v (err %v); want %d, %v", step, window, enabled, err, wantWindow, wantEnabled)
		}
	}

	launch("first launch", tool, 400000, true)
	if err := manager.SetSessionAutoCompact(id, 750000, false); err != nil {
		t.Fatal(err)
	}
	launch("an old file", tool, 750000, true)
	off := false
	tool.AutoCompactEnabled = &off
	launch("opted out", tool, 750000, false)
}
