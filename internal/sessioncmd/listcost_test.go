package sessioncmd

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/tmux"
)

// A list reads every running row's directory from the pane listings it took,
// one per server. The adopted pane beside the board's own sessions comes from
// the board's own listing, and a target that names a pane id needs no
// display-message of its own. Only the session-named target still asks
// tmux, because only tmux knows which of that session's panes is active.
//
// This pins a cost, not a result: about 1.4 s of CI, most of it starting tmux
// servers. TestListOutputIsPinned still pins what a list reports, so this is
// safe to delete if CI time matters more than catching the execs coming back.
func TestListReadsAdoptedDirectoriesFromItsListing(t *testing.T) {
	f := newListFixture(t)
	tmux.ResetExecCounts()
	if _, err := f.sessions.List(goldCaller, ListOptions{}); err != nil {
		t.Fatal(err)
	}
	counts := tmux.ExecCounts()
	t.Logf("tmux execs for one list: %v", counts)
	// Three servers: the board's own, the other one, and one not running.
	if counts["list-panes"] != 3 || counts["display-message"] != 1 {
		t.Errorf("one list ran list-panes %d times and display-message %d; want 3 and 1",
			counts["list-panes"], counts["display-message"])
	}
}
