package dialog

import (
	"os"
	"strings"
	"testing"
)

// agyPane reads a capture: the dialogs from testdata/antigravity, the rest
// from the status fixtures they were captured beside.
func agyPane(t *testing.T, name string) string {
	t.Helper()
	path := "../status/testdata/antigravity-1.5.24-" + name + ".txt"
	if name == "permission" || name == "trust-prompt" || name == "allow-creation" {
		path = "testdata/antigravity/antigravity-1.5.24-" + name + ".txt"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReadAntigravityPermission(t *testing.T) {
	screen, ok := ReadScreenFor("antigravity", agyPane(t, "permission"))
	if !ok || screen.Kind != ScreenPermission {
		t.Fatalf("screen = %+v, %v; want a permission prompt", screen, ok)
	}
	if want := "↑/↓ Navigate · tab Amend · ctrl+g edit/expand command · esc to cancel"; screen.Legend != want {
		t.Errorf("legend = %q, want %q", screen.Legend, want)
	}
	if want := "Requesting permission for: ls -la Run this command?"; screen.Prompt() != want {
		t.Errorf("prompt = %q, want %q", screen.Prompt(), want)
	}
	if len(screen.Choices) != 4 || screen.Choices[0] != (ScreenChoice{Number: 1, Label: "Yes, run command", Cursor: true}) ||
		screen.Choices[3] != (ScreenChoice{Number: 4, Label: "No, cancel"}) {
		t.Errorf("choices = %+v", screen.Choices)
	}
}

// A write outside the workspace asks "Allow creation of this file?" under
// the file's diff, with its own legend.
func TestReadAntigravityAllowCreation(t *testing.T) {
	screen, ok := ReadScreenFor("antigravity", agyPane(t, "allow-creation"))
	if !ok || screen.Kind != ScreenPermission {
		t.Fatalf("screen = %+v, %v; want a permission prompt", screen.Kind, ok)
	}
	if want := "↑/↓ Navigate · f full diff · esc to cancel"; screen.Legend != want {
		t.Errorf("legend = %q, want %q", screen.Legend, want)
	}
	if len(screen.Choices) != 3 || !screen.Choices[0].Cursor || screen.Choices[2].Label != "No, deny creation" {
		t.Errorf("choices = %+v", screen.Choices)
	}
	if !strings.Contains(screen.Prompt(), "Allow creation of this file?") {
		t.Errorf("prompt = %q", screen.Prompt())
	}
}

func TestReadAntigravityTrust(t *testing.T) {
	screen, ok := ReadScreenFor("antigravity", agyPane(t, "trust-prompt"))
	if !ok || screen.Kind != ScreenWorkspaceTrust {
		t.Fatalf("screen = %+v, %v; want the folder-trust dialog", screen, ok)
	}
	if len(screen.Choices) != 2 || !screen.Choices[0].Cursor || screen.Choices[1].Label != "No, exit" {
		t.Errorf("choices = %+v", screen.Choices)
	}
	if strings.Contains(screen.Legend, "esc") {
		t.Errorf("trust legend %q offers an Escape agy does not draw", screen.Legend)
	}
}

// No dialog at rest, mid-turn, or quoted in a reply above the composer.
func TestReadAntigravityNoDialog(t *testing.T) {
	for _, name := range []string{"turn-finished", "generating", "interrupted"} {
		if screen, ok := ReadScreenFor("antigravity", agyPane(t, name)); ok {
			t.Errorf("%s: read %+v", name, screen)
		}
	}
	quoted := strings.Replace(agyPane(t, "turn-finished"), "  calibration finished",
		"> 1. Yes, run command\n  2. No, cancel\n  ↑/↓ Navigate · enter Confirm", 1)
	if screen, ok := ReadAntigravityScreen(quoted); ok {
		t.Errorf("a quoted dialog above the composer read as live: %+v", screen)
	}
}
