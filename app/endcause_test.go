package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/singleton"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestEndWatchNamesWhatEndedTheRun(t *testing.T) {
	// noted waits for the listener, so a key sent next lands after it.
	noted := func(sig os.Signal) func(*endWatch) {
		return func(w *endWatch) {
			w.sigs <- sig
			for w.pending.Load() == nil {
				time.Sleep(time.Millisecond)
			}
		}
	}
	for _, tc := range []struct {
		name          string
		successor     string
		run           func(*endWatch)
		runErr        error
		wantCause     string
		wantSuccessor int
	}{
		{name: "quit key", run: func(*endWatch) {}, wantCause: "quit key"},
		{name: "error", run: func(*endWatch) {}, runErr: errors.New("boom"), wantCause: "error"},
		// Sent without waiting, so either the listener or stop's drain takes it.
		{name: "SIGTERM", run: func(w *endWatch) { w.sigs <- syscall.SIGTERM }, wantCause: "SIGTERM"},
		{name: "SIGINT", run: noted(syscall.SIGINT), runErr: tea.ErrInterrupted, wantCause: "SIGINT"},
		{name: "takeover", successor: "4242\n", run: noted(syscall.SIGTERM), wantCause: "superseded", wantSuccessor: 4242},
		{name: "key after a dropped signal", run: func(w *endWatch) {
			noted(syscall.SIGTERM)(w)
			w.filter(nil, tea.KeyPressMsg{Code: 'q', Text: "q"})
		}, wantCause: "quit key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.successor != "" {
				if err := os.WriteFile(filepath.Join(dir, singleton.SuccessorFileName), []byte(tc.successor), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			w := newEndWatch(dir, t.TempDir())
			w.start()
			tc.run(w)
			cause, successor := w.stop(tc.runErr)
			if cause != tc.wantCause || successor != tc.wantSuccessor {
				t.Fatalf("stop = %q, %d; want %q, %d", cause, successor, tc.wantCause, tc.wantSuccessor)
			}
		})
	}
}

// A board that has quit is Bubble Tea's to tear down, and a SIGTERM then
// kills it, so the watcher must no longer be the one holding the signal.
func TestEndWatchLetsGoAtTheQuit(t *testing.T) {
	w := newEndWatch(t.TempDir(), t.TempDir())
	w.start()
	w.filter(nil, tea.QuitMsg{})
	// Keeps this process alive. Every listener gets a signal in one pass, so
	// once held has it the watcher had it too, if it were still listening.
	held := make(chan os.Signal, 1)
	signal.Notify(held, syscall.SIGTERM)
	defer signal.Stop(held)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-held
	if cause, _ := w.stop(nil); cause != "quit key" {
		t.Fatalf("stop = %q after a SIGTERM past the quit, want %q", cause, "quit key")
	}
}

// A takeover and a kill both reach the board as the SIGTERM Bubble Tea quits
// on, and its shutdown line tells them apart.
func TestBoardLogsWhatEndedIt(t *testing.T) {
	script, err := exec.LookPath("script")
	if err != nil {
		t.Skip("script(1) is needed to give the board a terminal")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("the board polls a tmux server")
	}
	bin := buildFixture(t)
	socket := tmuxtest.Socket(t, "endcause")
	env := fixtureHome(t, "tmux_socket = \""+socket+"\"\n")
	home := envValue(env, "GATE_INBOX_HOME")
	logFile := filepath.Join(home, "board.log")
	env = append(env, "GATE_INBOX_LOG_FILE="+logFile, "GATE_INBOX_LOG_LEVEL=info", "NOOP_SCENARIO=quiet")
	t.Cleanup(func() { killTestServer(t, envValue(env, "TMUX_TMPDIR"), socket) })
	started := filepath.Join(home, "extensions", "noop", "started.txt")
	// started.txt is written while the board is still starting, before
	// anything handles SIGTERM, so a signal sent then kills it without a
	// shutdown line. The alternate screen is entered by Bubble Tea's first
	// frame, which program.Run draws after end.start has subscribed to
	// SIGTERM and after Run has started its own handler, which quits on it.
	pidOf := func(exited <-chan struct{}, out *boardOutput) int {
		var pid int
		out.waitFor(t, ansi.SetModeAltScreenSaveCursor, exited)
		line := waitForFile(t, started, "", exited, out)
		if _, err := fmt.Sscan(line, &pid); err != nil {
			t.Fatalf("started.txt = %q: %v", line, err)
		}
		if err := os.Remove(started); err != nil {
			t.Fatal(err)
		}
		return pid
	}

	_, firstExited, firstOut := startFixtureBoard(t, script, bin, env)
	pidOf(firstExited, firstOut)
	_, secondExited, secondOut := startFixtureBoard(t, script, bin, env)
	second := pidOf(secondExited, secondOut)
	select {
	case <-firstExited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the superseded board did not exit:\n%s", firstOut)
	}
	if err := syscall.Kill(second, syscall.SIGTERM); err != nil {
		t.Fatalf("signal the board: %v", err)
	}
	select {
	case <-secondExited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the board did not exit after SIGTERM:\n%s", secondOut)
	}

	logged, _ := os.ReadFile(logFile)
	for _, want := range []string{
		fmt.Sprintf("msg=shutdown cause=superseded successor=%d ", second),
		"msg=shutdown cause=SIGTERM successor=0 ",
		// A takeover names itself, so only the other SIGTERM has a
		// process table taken.
		fmt.Sprintf(`msg=signalled signal=SIGTERM successor=%d snapshot=""`, second),
	} {
		if !strings.Contains(string(logged), want) {
			t.Fatalf("the board log has no %q:\n%s", want, logged)
		}
	}
	snapshotOn(t, logLine(t, logFile, "msg=signalled signal=SIGTERM successor=0 "))
}
