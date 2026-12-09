package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/internal/procsnap"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestServerPIDOf(t *testing.T) {
	for env, want := range map[string]int{
		"/tmp/tmux-501/default,4242,0":  4242,
		"/tmp/odd,name/sock,4242,3":     4242,
		"":                              0,
		"/tmp/tmux-501/default,4242":    0,
		"/tmp/tmux-501/default,nopid,0": 0,
	} {
		if got := serverPIDOf(env); got != want {
			t.Errorf("serverPIDOf(%q) = %d, want %d", env, got, want)
		}
	}
}

// A process started without a terminal can only be hung up by kill, so no
// probe of tmux is made.
func TestHangupWithoutATerminalIsASignal(t *testing.T) {
	if got := hangupSource("/tmp/tmux-501/default,1,0", false, time.Hour); got != "signal from a process" {
		t.Fatalf("hangupSource = %q, want a signal from a process", got)
	}
}

// logLine waits for the line in path that contains every part.
func logLine(t *testing.T, path string, parts ...string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		for _, line := range strings.Split(string(data), "\n") {
			if containsAll(line, parts) {
				return line
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no line with %q in %s:\n%s", parts, path, data)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func containsAll(s string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

var snapshotAttr = regexp.MustCompile(`snapshot=("(?:[^"\\]|\\.)*"|\S+)`)

// snapshotOn reads the snapshot a log line names once it has been written,
// and checks it lists this test, which is running whatever was signalled.
func snapshotOn(t *testing.T, line string) string {
	t.Helper()
	m := snapshotAttr.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no snapshot on %q", line)
	}
	path := m[1]
	if unquoted, err := strconv.Unquote(path); err == nil {
		path = unquoted
	}
	if path == "" {
		t.Fatalf("no snapshot was taken: %q", line)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), procsnap.EndMark) {
			if !regexp.MustCompile(`(?m)^ *` + strconv.Itoa(os.Getpid()) + ` `).Match(data) {
				t.Fatalf("snapshot %s does not list this test's pid %d:\n%s", path, os.Getpid(), data)
			}
			return string(data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot %s never finished:\n%s", path, data)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A session's MCP server ends one of two ways: its session closes it, which
// is a normal end, or something kills it, which the board log has to name
// with what was running at the time.
func TestMCPServerLogsWhatEndedIt(t *testing.T) {
	bin := buildFixture(t)
	env := fixtureHome(t, "")
	logFile := filepath.Join(envValue(env, "GATE_INBOX_HOME"), "board.log")
	env = append(env, "GATE_INBOX_LOG_FILE="+logFile, "GATE_INBOX_LOG_LEVEL=info")

	t.Run("stdin closed", func(t *testing.T) {
		session := connectFixture(t, bin, env)
		if err := session.Close(); err != nil {
			t.Fatalf("close the session: %v", err)
		}
		line := logLine(t, logFile, `msg="MCP server exiting"`)
		for _, want := range []string{`cause="stdin closed"`, "parent=alive", "ppid=" + strconv.Itoa(os.Getpid()) + " ", "session=fixture-session"} {
			if !strings.Contains(line, want) {
				t.Fatalf("the exit line has no %q: %s", want, line)
			}
		}
	})

	t.Run("SIGTERM", func(t *testing.T) {
		server := exec.Command(bin, "mcp")
		server.Env = env
		client := mcp.NewClient(&mcp.Implementation{Name: "fixture-client", Version: "test"}, nil)
		session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: server}, nil)
		if err != nil {
			t.Fatalf("connect to the fixture's MCP server: %v", err)
		}
		if err := syscall.Kill(server.Process.Pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		pid := "pid=" + strconv.Itoa(server.Process.Pid) + " "
		line := logLine(t, logFile, `msg="MCP server signalled; exiting"`, pid)
		for _, want := range []string{"signal=SIGTERM", "ppid=" + strconv.Itoa(os.Getpid()) + " ", "session=fixture-session"} {
			if !strings.Contains(line, want) {
				t.Fatalf("the signal line has no %q: %s", want, line)
			}
		}
		snapshotOn(t, line)
		_ = session.Close()
		status, ok := server.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Fatalf("the server ended %v, want killed by SIGTERM as before", server.ProcessState)
		}
		if strings.Contains(readFile(t, logFile), `msg="MCP server exiting" cause="stdin closed" parent=alive pid=`+strconv.Itoa(server.Process.Pid)) {
			t.Fatal("a killed server also logged a normal exit")
		}
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A board hung up by its tmux server dying and one whose own pane was closed
// get the same SIGHUP; the log tells them apart, since only the first takes
// every other session with it.
func TestBoardNamesWhatHungItUp(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("the board runs in a tmux pane")
	}
	bin := buildFixture(t)
	for _, tc := range []struct {
		name string
		// Each kill names its server in the call itself: a kill whose -S is
		// added further away is one tmuxtest's static guard cannot vouch for.
		hang func(t *testing.T, tmux func(args ...string), server string, board int)
		want string
	}{
		{name: "server killed", hang: func(t *testing.T, tmux func(args ...string), server string, _ int) {
			tmux("-S", server, "kill-server")
		}, want: `source="tmux server gone"`},
		{name: "pane closed", hang: func(t *testing.T, tmux func(args ...string), server string, _ int) {
			tmux("-S", server, "kill-session", "-t", "board")
		}, want: `source="pane closed"`},
		{name: "kill", hang: func(t *testing.T, _ func(args ...string), _ string, board int) {
			if err := syscall.Kill(board, syscall.SIGHUP); err != nil {
				t.Fatal(err)
			}
		}, want: `source="signal from a process"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := tmuxtest.Socket(t, "hupagents")
			boardServer := tmuxtest.NewSocket("hupboard")
			env := fixtureHome(t, "tmux_socket = \""+agents+"\"\n")
			home := envValue(env, "GATE_INBOX_HOME")
			tmpdir := envValue(env, "TMUX_TMPDIR")
			logFile := filepath.Join(home, "board.log")
			env = append(env, "GATE_INBOX_LOG_FILE="+logFile, "GATE_INBOX_LOG_LEVEL=info", "NOOP_SCENARIO=quiet")
			t.Cleanup(func() {
				killTestServer(t, tmpdir, boardServer)
				killTestServer(t, tmpdir, agents)
			})
			boardServerPath := hostSocket(t, tmpdir, boardServer)
			tmux := func(args ...string) {
				t.Helper()
				cmd := exec.Command("tmux", args...)
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("tmux %s: %v\n%s", args, err, out)
				}
			}
			host := func(args ...string) {
				t.Helper()
				tmux(append([]string{"-S", boardServerPath}, args...)...)
			}
			// The second session keeps the server up when the board's pane closes.
			// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
			host("new-session", "-d", "-s", "keep", "sleep", "600")
			host("new-session", "-d", "-s", "board", "-x", "200", "-y", "50", bin)
			started := filepath.Join(home, "extensions", "noop", "started.txt")
			var board int
			waitUntil(t, 30*time.Second, "the board to start", func() bool {
				data, err := os.ReadFile(started)
				_, scanned := fmt.Sscan(string(data), &board)
				return err == nil && scanned == nil
			})

			tc.hang(t, tmux, boardServerPath, board)
			line := logLine(t, logFile, `msg="hung up; exiting"`)
			if !strings.Contains(line, tc.want) {
				t.Fatalf("the hangup line has no %s: %s", tc.want, line)
			}
			snapshotOn(t, line)
		})
	}
}
