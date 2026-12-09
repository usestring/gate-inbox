package extensionhost

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// An extension tells a prompt it can type at, one a draft alone holds, and
// one held by anything else apart by these two readings, so ReadPane has to
// hand both over as the board read them.
func TestPublicPaneCarriesWhatHoldsThePrompt(t *testing.T) {
	for _, tc := range []struct {
		name            string
		read            sessioncmd.BoardPane
		atPrompt, draft bool
	}{
		{"resting", sessioncmd.BoardPane{Live: true, AtPrompt: true}, true, false},
		{"a draft at the prompt", sessioncmd.BoardPane{Live: true, DraftStanding: true}, false, true},
		{"held by something else", sessioncmd.BoardPane{Live: true}, false, false},
	} {
		got := publicPane(tc.read)
		if got.AtPrompt != tc.atPrompt || got.DraftStanding != tc.draft {
			t.Errorf("%s: AtPrompt, DraftStanding = %v, %v; want %v, %v", tc.name, got.AtPrompt, got.DraftStanding, tc.atPrompt, tc.draft)
		}
	}
}
