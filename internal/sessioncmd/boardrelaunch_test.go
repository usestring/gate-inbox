package sessioncmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// boardRelaunchSession is a running session resting at its prompt, on
// conversation conv-<name>, filed at state.
func boardRelaunchSession(t *testing.T, h *sessionHarness, name, state string) store.Session {
	t.Helper()
	sess := paneRunning(t, h, name, "echoer", promptThenEcho, "❯")
	if err := h.store.SetAgentSessionID(sess.ID, "conv-"+name); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateStatus(sess.ID, state); err != nil {
		t.Fatal(err)
	}
	row, err := h.store.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// A session at rest, idle or finished, is ended and relaunched on the
// conversation it held, through the relaunch queue.
func TestBoardRelaunchRestartsASessionAtRestOnItsConversation(t *testing.T) {
	for _, state := range []string{status.Idle, status.Finished} {
		t.Run(state, func(t *testing.T) {
			h := newSessionHarness(t)
			h.sessions.newPacer = unpaced(h.sessions.configDir)
			before := boardRelaunchSession(t, h, "rest0001", state)
			got, err := h.sessions.BoardRelaunch(before.ID)
			if err != nil || !got.Running {
				t.Fatalf("BoardRelaunch: %+v, %v", got, err)
			}
			row, err := h.store.Get(before.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !row.AgentLaunchedAt.After(before.AgentLaunchedAt) {
				t.Error("the session was not relaunched: its launch time did not move")
			}
			if row.AgentSessionID != before.AgentSessionID {
				t.Errorf("the relaunch moved the conversation from %q to %q", before.AgentSessionID, row.AgentSessionID)
			}
			if !h.driver.Exists(before.ID) {
				t.Error("the session is not running after its relaunch")
			}
		})
	}
}

// A session that is not at rest is refused with ErrNotAtRest and left
// running exactly as it was: a relaunch never ends a turn.
func TestBoardRelaunchRefusesASessionNotAtRest(t *testing.T) {
	for _, state := range []string{status.Working, status.Waiting, status.Starting, status.Errored} {
		t.Run(state, func(t *testing.T) {
			h := newSessionHarness(t)
			h.sessions.newPacer = unpaced(h.sessions.configDir)
			before := boardRelaunchSession(t, h, "busy0001", state)
			if _, err := h.sessions.BoardRelaunch(before.ID); !errors.Is(err, extension.ErrNotAtRest) {
				t.Fatalf("BoardRelaunch of a %s session = %v, want ErrNotAtRest", state, err)
			}
			row, err := h.store.Get(before.ID)
			if err != nil || !row.AgentLaunchedAt.Equal(before.AgentLaunchedAt) || !h.driver.Exists(before.ID) {
				t.Errorf("a refused relaunch touched the session: launched %v (was %v), running %v, %v",
					row.AgentLaunchedAt, before.AgentLaunchedAt, h.driver.Exists(before.ID), err)
			}
		})
	}
}

// A dead session is revived on its conversation.
func TestBoardRelaunchRevivesADeadSession(t *testing.T) {
	h := newSessionHarness(t)
	h.sessions.newPacer = unpaced(h.sessions.configDir)
	before := boardRelaunchSession(t, h, "dead0001", status.Idle)
	if _, err := h.sessions.Kill(h.caller.ID, before.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	got, err := h.sessions.BoardRelaunch(before.ID)
	if err != nil || !got.Running || !h.driver.Exists(before.ID) {
		t.Fatalf("BoardRelaunch of a dead session: %+v, %v", got, err)
	}
	if row, _ := h.store.Get(before.ID); row.AgentSessionID != before.AgentSessionID {
		t.Errorf("the revive moved the conversation from %q to %q", before.AgentSessionID, row.AgentSessionID)
	}
}

// While another session is relaunching the relaunch is refused before
// anything is ended, and the extension asks again later.
func TestBoardRelaunchWaitsForNoOtherRelaunch(t *testing.T) {
	h := newSessionHarness(t)
	before := boardRelaunchSession(t, h, "queu0001", status.Idle)
	busy := launchpace.New(h.sessions.configDir, launchpace.Limits{}, nil)
	busy.Record("someone-else")
	h.sessions.newPacer = func(*runtime) *launchpace.Pacer { return busy }
	if _, err := h.sessions.BoardRelaunch(before.ID); !errors.Is(err, launchpace.ErrBusy) {
		t.Fatalf("BoardRelaunch with the queue busy = %v, want ErrBusy", err)
	}
	if row, _ := h.store.Get(before.ID); !row.AgentLaunchedAt.Equal(before.AgentLaunchedAt) || !h.driver.Exists(before.ID) {
		t.Error("a relaunch refused for the queue touched the session")
	}
}

// A session filed idle whose pane holds a dialog is not at rest: someone
// is being asked something, and ending the pane would lose the question.
func TestBoardRelaunchRefusesAPaneOnADialog(t *testing.T) {
	h := newSessionHarness(t)
	h.sessions.newPacer = unpaced(h.sessions.configDir)
	sess := paneRunning(t, h, "dlg00001", "dialog",
		`printf 'Do you want to proceed?\n  1. Yes\n  2. No\nEnter to confirm\n❯ '; sleep 60`, "Enter to confirm")
	if _, err := h.sessions.BoardRelaunch(sess.ID); !errors.Is(err, extension.ErrNotAtRest) {
		t.Fatalf("BoardRelaunch on a dialog = %v, want ErrNotAtRest", err)
	}
	if !h.driver.Exists(sess.ID) {
		t.Error("a refused relaunch ended the pane")
	}
}

// The row is read again once the relaunch queue's turn is taken, so a
// session that started a turn, was archived or moved into a pane of its own
// while the relaunch took its turn is left running as it is.
func TestBoardRelaunchReadsTheRowAgainAfterItsQueueTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *sessionHarness, string)
		want   func(error) bool
	}{
		{"took a turn", func(t *testing.T, h *sessionHarness, id string) {
			if err := h.store.UpdateStatus(id, status.Working); err != nil {
				t.Fatal(err)
			}
		}, func(err error) bool { return errors.Is(err, extension.ErrNotAtRest) }},
		{"archived", func(t *testing.T, h *sessionHarness, id string) {
			if err := h.store.SetArchived(id, true); err != nil {
				t.Fatal(err)
			}
		}, func(err error) bool { return err != nil && strings.Contains(err.Error(), "is archived") }},
		{"in a pane the board did not start", func(t *testing.T, h *sessionHarness, id string) {
			if err := h.store.SetTmuxTarget(id, "elsewhere", "%999"); err != nil {
				t.Fatal(err)
			}
		}, func(err error) bool { return err != nil && strings.Contains(err.Error(), "did not start") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSessionHarness(t)
			before := boardRelaunchSession(t, h, "late0001", status.Idle)
			paced := unpaced(h.sessions.configDir)
			// The queue's turn is taken after the first look at the row:
			// change the row there, as the poller or the operator would
			// while the relaunch waited for it.
			h.sessions.newPacer = func(r *runtime) *launchpace.Pacer {
				tc.change(t, h, before.ID)
				return paced(r)
			}
			if _, err := h.sessions.BoardRelaunch(before.ID); !tc.want(err) {
				t.Fatalf("BoardRelaunch of a session that %s during its queue turn = %v", tc.name, err)
			}
			row, err := h.store.Get(before.ID)
			if err != nil || !row.AgentLaunchedAt.Equal(before.AgentLaunchedAt) || !h.driver.Exists(before.ID) {
				t.Errorf("a refused relaunch touched the session: launched %v (was %v), running %v, %v",
					row.AgentLaunchedAt, before.AgentLaunchedAt, h.driver.Exists(before.ID), err)
			}
		})
	}
}
