package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/boardhelper"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// A board killed with no chance to clean up leaves the shared MCP server its
// sessions call. The next board in that home takes it over: the server's
// record names the new board, so it keeps running for as long as a board
// holds the home and stops once none has for boardhelper.FollowGrace,
// instead of running on, as these did, for days after the last board.
func TestANewBoardAdoptsTheSharedServerAKilledBoardLeft(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("the board runs in a tmux pane")
	}
	bin := buildFixture(t)
	agents := tmuxtest.Socket(t, "adoptagents")
	boardServer := tmuxtest.NewSocket("adoptboard")
	env := fixtureHome(t, "tmux_socket = \""+agents+"\"\n")
	home := envValue(env, "GATE_INBOX_HOME")
	tmpdir := envValue(env, "TMUX_TMPDIR")
	env = append(env, "NOOP_SCENARIO=quiet")
	// Runs after the servers are killed, so a board still writing its home
	// as it shuts down is gone before the home is removed.
	var boards []int
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for _, board := range boards {
			for syscall.Kill(board, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
	t.Cleanup(func() {
		killTestServer(t, tmpdir, boardServer)
		killTestServer(t, tmpdir, agents)
	})
	boardServerPath := hostSocket(t, tmpdir, boardServer)
	host := func(args ...string) {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-S", boardServerPath}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tmux %s: %v\n%s", args, err, out)
		}
	}
	// fixtureguard: a pane of this test's private tmux server, which the
	// next run's tmuxtest.Main reaps. It keeps the server up between boards.
	host("new-session", "-d", "-s", "keep", "cat")
	started := filepath.Join(home, "extensions", "noop", "started.txt")
	startBoard := func(session string) int {
		t.Helper()
		// The extension appends a line per start.
		if err := os.Remove(started); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		host("new-session", "-d", "-s", session, "-x", "200", "-y", "50", bin)
		var board int
		waitUntil(t, 30*time.Second, session+" to start", func() bool {
			data, err := os.ReadFile(started)
			_, scanned := fmt.Sscan(string(data), &board)
			return err == nil && scanned == nil
		})
		boards = append(boards, board)
		return board
	}
	first := startBoard("first")

	// Started the way a launch starts it (mcpshared.Ensure): detached, in a
	// session of its own, so nothing that ends the board reaches it.
	server := exec.Command(bin, mcpshared.Verb)
	server.Env = env
	server.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		server.Process.Kill()
		server.Wait()
	})
	follows := func(board int) func() bool {
		return func() bool {
			for _, rec := range boardhelper.Live(home) {
				if rec.PID == server.Process.Pid && rec.Kind == mcpshared.Verb {
					return rec.Board == board
				}
			}
			return false
		}
	}
	waitUntil(t, 30*time.Second, "the shared server to record the first board", follows(first))

	// SIGKILL: the first board runs no deferred cleanup at all.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	second := startBoard("second")
	// Inside the server's own FollowEvery, so it is the board that adopted
	// it, at start, and not the server noticing a new board on its own.
	waitUntil(t, boardhelper.FollowEvery/2, "the second board to adopt the shared server", follows(second))
	if err := syscall.Kill(server.Process.Pid, 0); err != nil {
		t.Fatalf("the shared server did not survive the restart: %v", err)
	}
}
