package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// stopRecorder is a private server that records when it is stopped and
// whether the TUI had exited by then.
type stopRecorder struct {
	tui     func() *os.Process
	stopped atomic.Bool
	tuiLive atomic.Bool
}

func (s *stopRecorder) Stop() {
	if p := s.tui(); p != nil && p.Signal(syscall.Signal(0)) == nil {
		s.tuiLive.Store(true)
	}
	s.stopped.Store(true)
}

// awaitFile polls for path until it exists or the test's patience runs out.
func awaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// A hangup meant for the pane reaches the TUI, and the private server is
// stopped only once the TUI has exited, so it never outlives the pane.
func TestRunTUIForwardsAHangupAndStopsTheServerAfterTheTUI(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	ready, hup, pidFile := filepath.Join(dir, "ready"), filepath.Join(dir, "hup"), filepath.Join(dir, "pid")
	// The TUI: records its pid, says it is up, and exits cleanly on SIGHUP.
	script := `trap 'echo hup > "$HUP"; exit 0' HUP; echo $$ > "$PID"; echo up > "$READY"; parent=$PPID; while kill -0 "$parent" 2>/dev/null; do sleep 0.05; done`
	t.Setenv("HUP", hup)
	t.Setenv("PID", pidFile)
	t.Setenv("READY", ready)

	var tuiPID atomic.Int64
	server := &stopRecorder{tui: func() *os.Process {
		p, _ := os.FindProcess(int(tuiPID.Load()))
		return p
	}}
	done := make(chan error, 1)
	go func() {
		done <- runTUI([]string{sh, "-c", script}, nil, server)
	}()

	awaitFile(t, ready)
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	tuiPID.Store(int64(pid))
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if server.stopped.Load() {
		t.Fatal("the server was stopped while the TUI was still running")
	}
	// The hangup tmux sends when the pane goes. runTUI has its handler in
	// place before the TUI starts, so this process does not die of it.
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runTUI: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the TUI did not exit on the forwarded hangup")
	}
	if _, err := os.Stat(hup); err != nil {
		t.Error("the TUI never received the hangup")
	}
	if !server.stopped.Load() {
		t.Error("the server was not stopped when the TUI exited")
	}
	if server.tuiLive.Load() {
		t.Error("the server was stopped before the TUI had exited")
	}
}

// A TUI that cannot start leaves no server behind.
func TestRunTUIStopsTheServerWhenTheTUICannotStart(t *testing.T) {
	server := &stopRecorder{tui: func() *os.Process { return nil }}
	if err := runTUI([]string{filepath.Join(t.TempDir(), "missing")}, nil, server); err == nil {
		t.Fatal("runTUI started a TUI that does not exist")
	}
	if !server.stopped.Load() {
		t.Error("the server was left running after the TUI failed to start")
	}
}
