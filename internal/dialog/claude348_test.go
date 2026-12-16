package dialog

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Claude Code 2.1.348 draws an Approval question whose prompt wraps over five
// "│"-ruled lines under "Ask · Approval". A parent's MCP server from before
// #1063 and #1153 read this screen as no choices at all and refused every
// answer to it; current code reads it as three options and keys the pick.
// The frame is a live 2.1.348 capture with its personal details replaced.
func TestClaude348LongApproval(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-2.1.348-w177-long-approval.txt")
	if err != nil {
		t.Fatal(err)
	}
	held, ok := Inspect(ansi.Strip(string(raw)))
	if !ok || held.Kind != KindAsk {
		t.Fatalf("read %+v (%v), want an AskUserQuestion", held, ok)
	}
	if len(held.Options) != 3 || held.Cursor != 1 || held.FreeText != 3 {
		t.Fatalf("read %+v", held)
	}
	if got, want := held.Choices(10), []string{"Yes, create all three", "No, I'll sign up myself"}; !slices.Equal(got, want) {
		t.Fatalf("choices %q, want %q", got, want)
	}
	if !strings.HasPrefix(held.Prompt, "Approval: should I also create new accounts") ||
		!strings.HasSuffix(held.Prompt, "earlier Farnell-only approval.") {
		t.Fatalf("prompt %q, want all five wrapped lines", held.Prompt)
	}
	if keys, err := AnswerKeys(held, "Yes, create all three"); err != nil || len(keys) == 0 {
		t.Fatalf("AnswerKeys = %q, %v; want the keys that pick the first option", keys, err)
	}
}
