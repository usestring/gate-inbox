package forge

import (
	"slices"
	"testing"
)

func TestOriginHintsReadBoardAndAgentSessions(t *testing.T) {
	body := "Fixes the thing, opened from gi_0000beef.\n\n- Session: `ses_fixtureConversation`\n" +
		"Not a session line: see gi_xyz and Session: later.\n"
	got := originHints(body)
	want := []string{"0000beef", "ses_fixtureConversation"}
	if !slices.Equal(got, want) {
		t.Fatalf("originHints = %v, want %v", got, want)
	}
	if got := originHints("no markers here"); got != nil {
		t.Fatalf("originHints of a plain body = %v, want none", got)
	}
}
