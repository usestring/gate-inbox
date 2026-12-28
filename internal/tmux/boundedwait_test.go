package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// boundedWaitBudget is the deadline these tests give the driver: short enough
// that a test waits it out quickly, long enough that a fork on a loaded CI
// runner still finishes inside it when it is meant to.
const boundedWaitBudget = 300 * time.Millisecond

func hangingDriver(t *testing.T) *Driver {
	t.Helper()
	driver := fakeTmux(t, hangingOn("bounded-wait-test"))
	driver.socket = "bounded-wait-test"
	driver.forkTimeoutOverride = boundedWaitBudget
	return driver
}

// requireAbandoned fails a call that did not end with ErrTimeout soon after
// the budget. The fake sleeps 30s, so anything near the budget is the
// deadline and not tmux answering.
func requireAbandoned(t *testing.T, name string, err error, elapsed time.Duration) {
	t.Helper()
	if !errors.Is(err, ErrTimeout) {
		t.Errorf("%s error = %v, want %v", name, err, ErrTimeout)
	}
	if elapsed > boundedWaitBudget+2*time.Second {
		t.Errorf("%s took %s, want it abandoned near %s", name, elapsed.Round(time.Millisecond), boundedWaitBudget)
	}
}

// Every tmux call holds the attach gate, so one with no deadline held every
// other call in the process -- the event loop's included -- for as long as
// the server it went to stayed busy.
func TestForkedCallsGiveUpOnAServerThatNeverAnswers(t *testing.T) {
	driver := hangingDriver(t)
	full := driver.args("set-option", "-g", "@bounded-wait", "1")

	start := time.Now()
	out, err := driver.combined(full)
	requireAbandoned(t, "combined", err, time.Since(start))
	if len(out) != 0 {
		t.Errorf("combined returned %q from a call that timed out", out)
	}

	start = time.Now()
	out, err = driver.output(full)
	requireAbandoned(t, "output", err, time.Since(start))
	if len(out) != 0 {
		t.Errorf("output returned %q from a call that timed out", out)
	}

	start = time.Now()
	err = driver.silent(full)
	requireAbandoned(t, "silent", err, time.Since(start))

	start = time.Now()
	_, err = driver.OpenPollControl(driver.socket)
	requireAbandoned(t, "OpenPollControl", err, time.Since(start))
	if live := driver.ControlClientsOn(driver.socket); live != 0 {
		t.Errorf("an anchor that timed out left %d client slots taken, want 0", live)
	}
}

// A client hands its stdout to the server, which lets go of it only once it
// gets round to the client having left. Here a child of the fake holds it
// instead. An answer whose pipe closes a while after the client exits is
// still the answer; one whose pipe outlives the grace may have lost its end,
// so it is a timeout and never a short answer.
func TestAnAnswerWhosePipeOutlivesTheClient(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hold   string
		budget time.Duration
		want   string
	}{
		{name: "let go within the grace", hold: "0.5", budget: 5 * time.Second, want: "answered\n"},
		{name: "held past the grace", hold: "3", budget: boundedWaitBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := fakeTmux(t, "sleep "+tc.hold+" &\necho answered\n")
			driver.forkTimeoutOverride = tc.budget
			full := driver.args("display-message", "-p", "#{pane_id}")
			for _, call := range []struct {
				name string
				run  func([]string) ([]byte, error)
			}{{"output", driver.output}, {"combined", driver.combined}} {
				out, err := call.run(full)
				if tc.want == "" {
					if !errors.Is(err, ErrTimeout) || len(out) != 0 {
						t.Errorf("%s() = %q, %v; want nothing and %v", call.name, out, err, ErrTimeout)
					}
				} else if err != nil || string(out) != tc.want {
					t.Errorf("%s() = %q, %v; want %q", call.name, out, err, tc.want)
				}
			}
		})
	}
}

// Callers relaunch, wake or sweep a session Exists calls gone, so a server
// that only failed to answer in time must not read as one without it.
func TestExistsReadsATimeoutAsUp(t *testing.T) {
	driver := hangingDriver(t)
	if !driver.Exists("0123abcd") {
		t.Error("Exists() = false on a server that never answered, want true")
	}

	// A server that does answer still answers for itself.
	driver.socket = "bounded-wait-elsewhere"
	if driver.Exists("0123abcd") {
		t.Error("Exists() = true on a socket with no server, want false")
	}
}

// neverGreetsTmux is a tmux whose server accepts a control client and never
// finishes its handshake. The client leaves on EOF, as tmux's does once its
// server gets to it; every other command answers at once.
func neverGreetsTmux(t *testing.T) (*Driver, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := strings.NewReplacer("CALLS", ShellQuote(calls)).Replace(`#!/bin/sh
[ "$1" = -u ] && shift
case "$*" in
*list-sessions*)
	echo ` + anchorSession + ` ;;
*attach-session*)
	echo attach >> CALLS
	cat >/dev/null
	echo left >> CALLS ;;
*) echo "$3" >> CALLS ;;
esac
`)
	stub := filepath.Join(dir, "tmux")
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	// Long enough that the attach is still waiting once a slow runner has
	// seen it start and watched the call behind it for requireHeld's window.
	return &Driver{bin: stub, socket: testSocket, forkTimeoutOverride: 2 * time.Second}, calls
}

// The attach holds the gate exclusively while it waits for the greeting, so
// a server that never sent one held every tmux call in the process for good.
// The wait now ends at the deadline, lets the calls behind it through, and
// leaves the client to exit on its own; its slot goes back exactly once.
func TestAnAttachThatIsNeverGreetedLetsTheGateGo(t *testing.T) {
	driver, calls := neverGreetsTmux(t)
	socket := driver.socket
	// Another client already holds a slot, so a second give-back shows up as
	// a count below it rather than vanishing at the pool's floor of zero.
	if !driver.controls.reserve(socket) {
		t.Fatal("reserve: pool refused the first client")
	}

	type opened struct {
		control *Control
		err     error
		took    time.Duration
	}
	attached := make(chan opened, 1)
	start := time.Now()
	go func() {
		control, err := driver.OpenPollControl(socket)
		attached <- opened{control, err, time.Since(start)}
	}()
	waitForCall(t, calls, "attach")

	behind := make(chan error, 1)
	go func() { behind <- driver.silent(driver.args("set-option", "-g", "@bounded-wait", "1")) }()
	requireHeld(t, behind, "a tmux call ran while an attach still held the gate")

	got := <-attached
	if !errors.Is(got.err, errAttachPending) || got.control != nil {
		t.Fatalf("OpenPollControl() = %v, %v; want nil, %v", got.control, got.err, errAttachPending)
	}
	if got.took < driver.forkBudget() || got.took > driver.forkBudget()+2*time.Second {
		t.Errorf("OpenPollControl() gave up after %s, want near %s", got.took.Round(time.Millisecond), driver.forkBudget())
	}
	select {
	case err := <-behind:
		if err != nil {
			t.Errorf("the call held behind the attach: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call held behind the attach never ran")
	}

	waitForCall(t, calls, "left")
	deadline := time.Now().Add(5 * time.Second)
	for driver.ControlClientsOn(socket) != 1 {
		if live := driver.ControlClientsOn(socket); live < 1 {
			t.Fatalf("live clients = %d after the client left, want 1: its slot went back twice", live)
		}
		if time.Now().After(deadline) {
			t.Fatalf("live clients = %d after the client left, want 1: its slot never went back", driver.ControlClientsOn(socket))
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if live := driver.ControlClientsOn(socket); live != 1 {
		t.Errorf("live clients = %d once the client was reaped, want 1", live)
	}
	// The held call and the client's exit both follow the deadline, in
	// either order.
	if got, want := slices.Sorted(slices.Values(readCalls(t, calls))), []string{"attach", "left", "set-option"}; !slices.Equal(got, want) {
		t.Errorf("tmux calls = %q, want %q in any order", got, want)
	}
}
