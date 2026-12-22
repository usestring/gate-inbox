package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

// The transcript parser tells the board's own typing from the user's by the
// band alone, so every envelope must open with it: a keep-warm that did not
// would be read back as the session's task and the row renamed after it.
func TestEveryEnvelopeOpensWithTheBand(t *testing.T) {
	cases := map[string]string{
		"extension": store.ExtensionSenderID("cache-warden"),
		"system":    store.SystemSenderID,
		"agent":     "7c1d90ab",
	}
	for name, sender := range cases {
		for _, taught := range []bool{false, true} {
			msg := typicalMessage()
			msg.SenderID = sender
			if got := inboxEnvelope(msg, "claude", taught, messageContext{}); !band.Has(got) {
				t.Errorf("%s (taught %v) envelope does not open with %q: %.80q", name, taught, band.Tag, got)
			}
		}
	}
}

// Whether a session's work is finished is read back from its transcript
// through search.ClassifyTurn, which tells another agent's message by its
// header: it is work however it is worded. A header the classifier does not
// know sends an agent's "not a task" to the chores, so each one has to stay
// in step with it, and an extension's keep-alive has to stay a chore.
func TestEnvelopesReadBackAsTheirTurn(t *testing.T) {
	agents := map[string]messageContext{
		"peer":                   {},
		"parent":                 {FromSpawner: true, ParentRuleShown: true},
		"parent, rule not shown": {FromSpawner: true},
	}
	for name, ctx := range agents {
		for _, taught := range []bool{false, true} {
			for _, body := range []string{"FYI, not a task: the deploy is done.", "Fix the failing test. Then continue."} {
				msg := typicalMessage()
				msg.Body = body
				text := inboxEnvelope(msg, "claude", taught, ctx)
				if got := search.ClassifyTurn(text); got != search.TurnWork {
					t.Errorf("%s (taught %v) agent message reads as turn %d, want work: %.120q", name, taught, got, text)
				}
			}
		}
	}
	for _, taught := range []bool{false, true} {
		msg := typicalMessage()
		msg.SenderID = store.ExtensionSenderID("cache-warden")
		msg.Body = "Automatic prompt-cache keep-alive, not a task. Reply with only the word ok."
		text := inboxEnvelope(msg, "claude", taught, messageContext{})
		if got := search.ClassifyTurn(text); got != search.TurnChore {
			t.Errorf("extension keep-alive (taught %v) reads as turn %d, want a chore: %.120q", taught, got, text)
		}
	}
}
