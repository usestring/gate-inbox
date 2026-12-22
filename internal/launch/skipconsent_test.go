package launch

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// A claude launch with permissions skipped carries the operator's consent to
// bypass mode in its own --settings file, so Claude Code does not stop it on
// the Bypass Permissions warning; a relaunch of the same session with its
// prompts back carries none and goes back to the shared file.
func TestSkipLaunchCarriesBypassConsentInItsOwnSettings(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude, SkipPermissionsFlag: "--dangerously-skip-permissions"}
	const id = "abcd1234"
	path := manager.SessionSettingsPath(id)

	command, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, path) {
		t.Fatalf("skip launch %q does not carry the session's own settings %s", command, path)
	}
	if !consentIn(t, path) {
		t.Fatalf("%s carries no skipDangerousModePermissionPrompt", path)
	}
	// A grant written mid-session keeps the consent the launch carried.
	if _, err := manager.WriteSessionSettings(id, nil); err != nil {
		t.Fatal(err)
	}
	if !consentIn(t, path) {
		t.Fatal("rewriting the session's grants dropped its consent")
	}

	command, _, err = Environment(manager, "claude", tool, tool.Command, id, "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(command, path) {
		t.Fatalf("launch with prompts on %q still carries the session's own settings", command)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("session settings with nothing left in them were kept: %v", err)
	}
}

// A tool with no skip flag runs with its prompts whatever the row says, so
// its launch carries no consent either.
func TestNoConsentWithoutASkipFlag(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	const id = "abcd1234"
	if _, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", "", true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manager.SessionSettingsPath(id)); !os.IsNotExist(err) {
		t.Fatalf("a tool with no skip flag got its own settings file: %v", err)
	}
}

func consentIn(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Skip bool `json:"skipDangerousModePermissionPrompt"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	return settings.Skip
}
