package hooks

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
)

// A turn that ended between two looks shows in the lines read since the
// last one, even when the next turn has started and the newest line says
// working again. A dialog's waiting line is not an ending.
func TestEndedTurnFindsARestBetweenTwoTurns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []Event
		want   bool
	}{
		{"turn ended, next one started", []Event{{status.Working, "PostToolUse"}, {status.Finished, "Stop"}, {status.Working, "UserPromptSubmit"}}, true},
		{"turn failed", []Event{{status.Errored, "StopFailure"}}, true},
		{"prompt a turn gate held", []Event{{status.Working, "UserPromptSubmit"}, {status.Idle, HeldPromptEvent}}, true},
		{"same turn still running", []Event{{status.Working, "PreToolUse"}, {status.Working, "PostToolUse"}}, false},
		{"turn stopped on a dialog", []Event{{status.Working, "PreToolUse"}, {status.Waiting, "Notification"}}, false},
		{"nothing", nil, false},
	} {
		if got := EndedTurn(tc.events); got != tc.want {
			t.Errorf("%s: EndedTurn = %v, want %v", tc.name, got, tc.want)
		}
	}
}
