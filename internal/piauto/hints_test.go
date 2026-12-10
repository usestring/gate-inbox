package piauto

import (
	"strings"
	"testing"
)

// Context the user approved on the board reaches the classifier as its
// own field, trimmed, cut and capped, and is absent when there is none.
func TestStateCarriesApprovedHints(t *testing.T) {
	long := strings.Repeat("y", 5000)
	state := State(Request{Tool: "Bash", Input: map[string]any{"command": "make seed"},
		Hints: []string{"  seeding the local db is local testing ", "", long, "three", "four"}})
	hints, ok := state["user_approved_context"].([]string)
	if !ok || len(hints) != recentTurns {
		t.Fatalf("hints = %#v", state["user_approved_context"])
	}
	if hints[0] != "seeding the local db is local testing" || len([]rune(hints[1])) != messageChars+1 || hints[2] != "three" {
		t.Errorf("hints = %q", hints)
	}
	if _, ok := State(Request{Tool: "Bash", Input: map[string]any{"command": "ls"}})["user_approved_context"]; ok {
		t.Error("a call with no hints carries the field")
	}
}
