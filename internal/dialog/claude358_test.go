package dialog

import (
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// lowercaseLegend is a pane with its legend's key names as Claude Code
// 2.1.358 draws them.
func lowercaseLegend(pane string) string {
	return strings.NewReplacer("Enter to confirm", "enter to confirm", "Esc to cancel", "esc to cancel").Replace(pane)
}

// The add-directory prompt is a dialog that ends in a legend, so a send typed
// at it is held even where Inspect reads no numbered rows: its Enter would
// pick "No, exit".
func TestClaude358AddDirectoryPromptIsStanding(t *testing.T) {
	raw, err := os.ReadFile("../status/testdata/claude-2.1.358-add-directory.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	if !Standing(pane) {
		t.Fatal("the add-directory prompt does not read as a standing dialog")
	}
	screen, ok := ReadScreen(pane)
	if !ok || len(screen.Choices) != 2 || !screen.DirectoryTrust() {
		t.Fatalf("ReadScreen = %+v (%v)", screen, ok)
	}
}

// A permission prompt under the lowercase legend is still a permission
// prompt: the person's to answer, never this program's.
func TestLowercasePermissionPromptIsAnApproval(t *testing.T) {
	held, ok := Inspect(lowercaseLegend(capturedPermissionPane))
	if !ok || held.Kind != KindApproval || !held.Guarded() {
		t.Fatalf("read %+v (%v), want a guarded permission prompt", held, ok)
	}
}

// The 2.1.339 multi-select's free-text and Submit rows close with the
// permission prompt's verb; lowercased, the boxes still make it a question.
func TestLowercaseMultiSelectConfirmLegendIsAQuestion(t *testing.T) {
	for _, frame := range []string{"w40-ms-on-free-text", "w50-ms-on-submit"} {
		t.Run(frame, func(t *testing.T) {
			pane := ansi.Strip(read339(t, frame))
			lower := lowercaseLegend(pane)
			if lower == pane {
				t.Fatal("frame no longer draws the legend it exists for")
			}
			held, ok := Inspect(lower)
			if !ok || held.Kind != KindAsk || !held.MultiSelect {
				t.Fatalf("read %+v (%v), want a multi-select question", held, ok)
			}
		})
	}
}
