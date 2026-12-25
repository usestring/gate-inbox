package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scratchDemo stands up what a demo leaves behind if nothing cleans up: a
// home holding the board's files, a tmux directory and a tmux server with a
// fake agent in it.
func scratchDemo(t *testing.T) (socket, tmuxDir, home string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	// A unix socket path is capped near 100 bytes; t.TempDir is too long.
	tmuxDir, err := os.MkdirTemp("/tmp", "gi-demo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })
	t.Setenv("TMUX_TMPDIR", tmuxDir)
	home = filepath.Join(t.TempDir(), "home")
	for _, f := range []string{"state.db", "keys.toml", "bin/gh", "logs/gate-inbox.log"} {
		path := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	socket = "gi-demo-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start the test tmux server: %v: %s", err, out)
	}
	t.Cleanup(func() { killDemoServer(socket) })
	return socket, tmuxDir, home
}

// assertDemoGone fails unless the demo's server, tmux directory and home are
// all gone.
func assertDemoGone(t *testing.T, socket, tmuxDir, home string) {
	t.Helper()
	if exec.Command("tmux", "-L", socket, "has-session").Run() == nil {
		t.Error("the demo's tmux server is still running")
	}
	for _, dir := range []string{tmuxDir, home} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s is still there (stat: %v)", dir, err)
		}
	}
}

// Closing the demo's terminal or killing it must still take its tmux server
// and fake agents down and remove its scratch home, before the demo exits:
// the deferred teardown never runs on those signals.
func TestTheDemoCleansUpWhenItsTerminalCloses(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			socket, tmuxDir, home := scratchDemo(t)
			sigs := make(chan os.Signal, 1)
			exited := make(chan int, 1)
			stop := cleanUpOnSignals(sigs, demoCleanup(socket, tmuxDir, home, false), func(code int) {
				assertDemoGone(t, socket, tmuxDir, home)
				exited <- code
			})
			defer stop()
			sigs <- sig
			select {
			case code := <-exited:
				if code != 128+int(sig) {
					t.Fatalf("exit code = %d; want %d", code, 128+int(sig))
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("%v did not end the demo", sig)
			}
		})
	}
}

// The board answers a hangup itself, exiting without running any defer, and
// it may hear the signal before the demo does. That exit runs the demo's
// cleanup first, so the scratch home is gone however the race goes.
func TestTheBoardsHangupExitRunsTheDemosCleanup(t *testing.T) {
	socket, tmuxDir, home := scratchDemo(t)
	cleanup := demoCleanup(socket, tmuxDir, home, false)
	atHangupExit.Store(&cleanup)
	defer atHangupExit.Store(nil)
	runAtHangupExit()
	assertDemoGone(t, socket, tmuxDir, home)

	src, err := os.ReadFile("board.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	run, exit := strings.Index(text, "runAtHangupExit()"), strings.Index(text, "os.Exit(exitHangup)")
	if run < 0 || exit < 0 || run > exit {
		t.Fatal("the board's hangup handler must run runAtHangupExit() before os.Exit(exitHangup)")
	}
}

// --keep leaves the home for inspection but still takes the server down.
func TestTheDemoKeepsItsHomeWithKeep(t *testing.T) {
	socket, tmuxDir, home := scratchDemo(t)
	demoCleanup(socket, tmuxDir, home, true)()
	if _, err := os.Stat(filepath.Join(home, "state.db")); err != nil {
		t.Fatalf("--keep removed the home: %v", err)
	}
	if exec.Command("tmux", "-L", socket, "has-session").Run() == nil {
		t.Error("the demo's tmux server is still running with --keep")
	}
}

// The demo's own signals include both that skip the deferred teardown.
func TestTheDemoListensForHangupAndTerm(t *testing.T) {
	ch := demoSignals()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case sig := <-ch:
		if sig != syscall.SIGHUP {
			t.Fatalf("got %v; want SIGHUP", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the demo does not hear SIGHUP")
	}
}
