package sessioncmd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// unpaced is a relaunch queue that never holds a launch back.
func unpaced(dir string) func(*runtime) *launchpace.Pacer {
	return func(*runtime) *launchpace.Pacer {
		return launchpace.New(dir, launchpace.Limits{MinGap: time.Nanosecond}, func(string, time.Time) bool { return true })
	}
}

// While another session is relaunching, a board extension's switch is
// refused before the row is touched: the session keeps running on the
// account it is on, and the extension asks again later.
func TestABusyRelaunchQueueRefusesABoardSwitchUntouched(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker", Tool: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	busy := launchpace.New(h.sessions.configDir, launchpace.Limits{}, nil)
	busy.Record("someone-else")
	h.sessions.newPacer = func(*runtime) *launchpace.Pacer { return busy }

	if _, err := h.sessions.BoardSwitchAccount(created.ID, "alice1", false); !errors.Is(err, launchpace.ErrBusy) {
		t.Fatalf("BoardSwitchAccount with the queue busy = %v, want ErrBusy", err)
	}
	if row, _ := h.store.Get(created.ID); row.Account != "" {
		t.Errorf("a refused switch re-pointed the row to %q", row.Account)
	}
	if !h.driver.Exists(created.ID) {
		t.Error("a refused switch ended the session")
	}
}

// A switch off an account whose limit already cut the session off goes
// ahead: it starts beside one relaunch still in flight.
func TestABoardSwitchAheadRunsBesideOneRelaunch(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker", Tool: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	busy := launchpace.New(h.sessions.configDir, launchpace.Limits{MinGap: time.Nanosecond}, nil)
	busy.Record("someone-else")
	h.sessions.newPacer = func(*runtime) *launchpace.Pacer { return busy }

	if _, err := h.sessions.BoardSwitchAccount(created.ID, "alice1", true); err != nil {
		t.Fatalf("BoardSwitchAccount ahead beside one relaunch = %v, want it moved", err)
	}
	if row, _ := h.store.Get(created.ID); row.Account != "ALICE1" {
		t.Errorf("row on %q, want ALICE1", row.Account)
	}
}

// A relaunch has rested only once its own launch is stamped and its pane
// shows it resting; the row's status alone, which a relaunch writes before
// the CLI draws anything, does not count.
func TestARelaunchRestsOnlyOnItsOwnLaunch(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	runtime, err := h.sessions.open()
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.store.Close()
	since := time.Now()

	stale := store.Session{ID: uuid.NewString()[:8], Name: "stale", Tool: "claude", Cwd: h.caller.Cwd, Status: status.Idle, AgentLaunchedAt: since.Add(-time.Minute)}
	dead := store.Session{ID: uuid.NewString()[:8], Name: "dead", Tool: "claude", Cwd: h.caller.Cwd, Status: status.Dead, AgentLaunchedAt: since.Add(time.Second)}
	gone := store.Session{ID: uuid.NewString()[:8], Name: "gone", Tool: "claude", Cwd: h.caller.Cwd, Status: status.Idle, AgentLaunchedAt: since.Add(time.Second)}
	for _, sess := range []store.Session{stale, dead, gone} {
		if err := h.store.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
		if err := h.store.SetAgentLaunchedAt(sess.ID, sess.AgentLaunchedAt); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.relaunchRested(stale.ID, since) {
		t.Error("an idle row whose launch predates the slot read as rested")
	}
	if !runtime.relaunchRested(dead.ID, since) {
		t.Error("a dead row was still waited on")
	}
	if !runtime.relaunchRested(gone.ID, since) {
		t.Error("a row with no pane was still waited on")
	}
	if !runtime.relaunchRested("no-such-row", since) {
		t.Error("a deleted row was still waited on")
	}
}

// A row handed on while its switch waited for a relaunch turn is refused
// once the turn arrives, before anything is relaunched or re-pointed.
func TestASwitchReplacedWhileQueuedIsRefusedAtItsTurn(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker", Tool: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	successor := store.Session{ID: uuid.NewString()[:8], Name: "worker-2", Tool: "claude", Cwd: t.TempDir(), Status: status.Idle}
	if err := h.store.CreateSession(successor); err != nil {
		t.Fatal(err)
	}
	inner := unpaced(h.sessions.configDir)
	// The pacer is built after the first check and before the relaunch, so
	// handing the row on here is a switch that landed during the queue.
	h.sessions.newPacer = func(r *runtime) *launchpace.Pacer {
		if err := h.store.CompleteMigration(created.ID, successor.ID); err != nil {
			t.Error(err)
		}
		return inner(r)
	}
	before, err := h.store.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.sessions.BoardSwitchAccount(created.ID, "alice1", false)
	if err == nil || !strings.Contains(err.Error(), "already replaced by "+successor.ID) {
		t.Fatalf("BoardSwitchAccount replaced mid-queue = %v, want the replacement refusal", err)
	}
	if row, _ := h.store.Get(created.ID); row.Account != "" {
		t.Errorf("a refused switch re-pointed the row to %q", row.Account)
	}
	after, _ := h.store.ListSessions(true)
	if len(after) != len(before) {
		t.Errorf("a refused switch left a row behind: %d before, %d after", len(before), len(after))
	}
}
