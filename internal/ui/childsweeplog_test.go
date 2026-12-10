package ui

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// The child sweep runs on the poll clock, so a refusal it logs at info is
// logged every pass for as long as what it refused stands. A hold for
// background work did exactly that (2,147 identical lines for one child in an
// afternoon) and was fixed on its own; the sweep's other three refusals have
// the same shape, and each of these pins one of them to a line when it starts
// and not on every pass it lasts, while what the sweep refused stays refused.

func infoLines(t *testing.T, path, msg string) int {
	t.Helper()
	return strings.Count(readLog(t, path), "level=INFO msg=\""+msg+"\"")
}

// launchShell puts a row of the shell tool tool on a live pane running
// command, under parent.
func launchShell(t *testing.T, m *Model, id, parent, group, command, st string) {
	t.Helper()
	m.cfg.Tools["shelltest"] = config.Tool{Command: command, Shell: true, DefaultStatus: st}
	row := store.Session{ID: id, Name: id, Tool: "shelltest", Cwd: t.TempDir(),
		Group: group, ParentID: parent, SpawnedBy: parent, Status: st}
	if err := m.store.LaunchSessionLeaf(row, func() error {
		return m.tmux.Create(row.ID, row.Cwd, command, nil, 80, 24)
	}); err != nil {
		t.Fatalf("launch %s: %v", id, err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(id) })
}

func TestADeadRowOverALivePaneIsLoggedOnceNotEveryPass(t *testing.T) {
	m, _, kid := finishedFanOut(t)
	m.cfg.Children.AutoArchiveAfter.Duration = time.Nanosecond
	if err := m.store.UpdateStatus(kid.ID, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	loadStoredRows(t, m)
	path := logToTemp(t)

	for range 3 {
		runChildSweep(t, m)
	}
	if got := infoLines(t, path, "child sweep left a dead row whose pane is still up"); got != 1 {
		t.Fatalf("three sweeps over one dead row with a live pane logged it %d times at info, want once", got)
	}
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived || !m.tmux.Exists(kid.ID) {
		t.Fatalf("the sweep stopped leaving a dead row whose pane is up: %+v, %v", row, err)
	}
}

func TestAnExitedChildWhoseTerminalIsUpIsLoggedOnceNotEveryPass(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	m.cfg.Children.AutoArchiveAfter.Duration = time.Nanosecond
	if err := m.tmux.Kill(kid.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if err := m.store.UpdateStatus(kid.ID, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	launchShell(t, m, "termkid1", kid.ID, parent.Group, "cat", status.Idle)
	loadStoredRows(t, m)
	path := logToTemp(t)

	for range 3 {
		runChildSweep(t, m)
	}
	if got := infoLines(t, path, "child sweep left an exited child whose terminal is still up"); got != 1 {
		t.Fatalf("three sweeps over one exited child with a live terminal logged it %d times at info, want once", got)
	}
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived {
		t.Fatalf("the sweep filed an exited child whose terminal is up: %+v, %v", row, err)
	}
	if !m.tmux.Exists("termkid1") {
		t.Fatal("the sweep ended the terminal")
	}
}

func TestATerminalRunningACommandIsLoggedOnceNotEveryPass(t *testing.T) {
	m, parent, _ := finishedFanOut(t)
	launchShell(t, m, "busykid1", parent.ID, parent.Group, "sh -c 'sleep 300 & wait'", status.Finished)
	relayRest(t, m, parent, store.Session{ID: "busykid1", Name: "busykid1"}, true)
	loadStoredRows(t, m)

	// The command is a child of the pane's shell a moment after the pane opens.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if pid, err := m.tmux.PanePID("busykid1"); err == nil && agentsession.ChildrenOf(pid, agentsession.NewProcs()) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the terminal never started its command")
		}
		time.Sleep(50 * time.Millisecond)
	}
	path := logToTemp(t)

	for range 3 {
		runChildSweep(t, m)
	}
	if got := infoLines(t, path, "child sweep held a terminal whose shell is still running a command"); got != 1 {
		t.Fatalf("three sweeps over one busy terminal logged it %d times at info, want once", got)
	}
	if row, err := m.store.Get("busykid1"); err != nil || row.Archived || !m.tmux.Exists("busykid1") {
		t.Fatalf("the sweep stopped holding a terminal that is running a command: %+v, %v", row, err)
	}
}

// A hold is news when it starts, when its reason changes, and when it comes
// back after lifting; the same hold again is not. Each kind is its own hold,
// and a hold with no reason of its own still starts out as news.
func TestAHoldIsLoggedWhenItStartsChangesOrReturnsAndNotWhileItStands(t *testing.T) {
	logs := &childHoldLog{}
	atInfo := func(f func(string, ...any)) bool {
		return reflect.ValueOf(f).Pointer() == reflect.ValueOf(logging.Info).Pointer()
	}
	sweep := func(holds ...[3]string) (infos []bool) {
		held := map[string]string{}
		for _, h := range holds {
			infos = append(infos, atInfo(logs.level(held, h[0], "kid", h[1])))
		}
		logs.keep(held)
		return infos
	}
	check := func(step string, got []bool, want ...bool) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: at info = %v, want %v", step, got, want)
		}
	}

	check("first sweep", sweep([3]string{"dead row", ""}), true)
	check("same hold again", sweep([3]string{"dead row", ""}), false)
	check("same hold a third time", sweep([3]string{"dead row", ""}), false)
	check("its reason changed", sweep([3]string{"background work", "[a] 1"}), true)
	check("same reason", sweep([3]string{"background work", "[a] 1"}), false)
	check("reason changed again", sweep([3]string{"background work", "[a b] 2"}), true)
	check("two kinds at once, one already known", sweep(
		[3]string{"background work", "[a b] 2"}, [3]string{"terminal up", ""}), false, true)
	check("both stand", sweep(
		[3]string{"background work", "[a b] 2"}, [3]string{"terminal up", ""}), false, false)
	check("lifted", sweep())
	check("back again after lifting", sweep([3]string{"terminal up", ""}), true)
}
