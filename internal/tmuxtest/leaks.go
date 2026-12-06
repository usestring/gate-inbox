package tmuxtest

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A tmux server that nobody kills outlives the test that started it, and the
// test binary that ran the test, for as long as something holds it open. A
// session does, and so does a control client: the manager's poll anchor keeps a
// server up for as long as its client stays attached. Once the private
// directory its socket lives in is removed, nothing can reach the server again
// either, and it stays until somebody finds its pid. Servers like that, weeks
// old and idle, were found on a development host started by test suites that
// drive a built manager the same way.
//
// Teardown has always killed what a run left in its directory, which is why
// this suite does not accumulate them, and also why nothing noticed a test
// that skipped its own cleanup: the same sweep hid it. This is the check that
// does not hide it. Before teardown sweeps, a run that finished with a server
// still answering has leaked one, and fails.

// LeakedServer is a tmux server still running in a run's private directory
// after its tests ended.
type LeakedServer struct {
	// Socket is the server's socket file name, which carries the family a
	// test asked tmuxtest.Socket for and so says which fixture started it.
	Socket string
	PID    int
	// Sessions are the session names it still holds.
	Sessions []string
}

// leakGrace is how long a run waits for a server that is on its way out. A
// test that ends its last session instead of killing the server leaves one
// that exits a moment later, which is not a leak. It is short because a server
// that is still there after it was not on its way out.
const leakGrace = 3 * time.Second

// probeTimeout bounds one list-sessions. A server that does not answer is
// counted as running: a hung server is the worst leak, not an absent one.
const probeTimeout = 5 * time.Second

// LeakedServers lists the servers still answering in this run's private
// directory. A server that is on its way out is given up to grace to finish
// exiting before it is reported.
//
// Only sockets are looked at, and only in this run's own directory: every
// socket a test names resolves there (see Check), so nothing in it is anybody
// else's server. A socket file with no server behind it is not a leak; tmux
// leaves one behind on every exit.
func LeakedServers(grace time.Duration) []LeakedServer {
	if privateDir == "" {
		return nil
	}
	dir := filepath.Join(privateDir, fmt.Sprintf("tmux-%d", os.Getuid()))
	deadline := time.Now().Add(grace)
	for {
		leaked := liveServersIn(dir)
		if len(leaked) == 0 || !time.Now().Before(deadline) {
			return leaked
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func liveServersIn(dir string) []LeakedServer {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var live []LeakedServer
	for _, entry := range entries {
		if entry.Type()&fs.ModeSocket == 0 {
			continue
		}
		if server, ok := probeServer(filepath.Join(dir, entry.Name())); ok {
			server.Socket = entry.Name()
			live = append(live, server)
		}
	}
	return live
}

// probeServer asks the server on a socket path who it is. list-sessions is the
// probe because it never starts a server (see ServerAlive).
func probeServer(path string) (LeakedServer, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "-S", path, "list-sessions", "-F", "#{pid} #{session_name}").Output()
	if ctx.Err() != nil {
		return LeakedServer{}, true
	}
	if err != nil {
		return LeakedServer{}, false
	}
	var server LeakedServer
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pid, name, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(pid); err == nil {
			server.PID = n
		}
		server.Sessions = append(server.Sessions, name)
	}
	sort.Strings(server.Sessions)
	return server, true
}

// failOnLeaks is the verdict of a run that ended with code: the same code when
// no server was left running, and failure, with a report of each, when one
// was. A run that already failed keeps its own code, since the leak is a
// second finding and not a replacement for the first.
func failOnLeaks(code int, report io.Writer, grace time.Duration) int {
	leaked := LeakedServers(grace)
	if len(leaked) == 0 {
		return code
	}
	fmt.Fprintf(report, "tmuxtest: FAIL: the tests left %d tmux server(s) running:\n", len(leaked))
	for _, l := range leaked {
		fmt.Fprintf(report, "  %s (pid %d) still holds sessions %v\n", l.Socket, l.PID, l.Sessions)
	}
	fmt.Fprintln(report, "  A test that starts a server must end it: take the socket from tmuxtest.Socket(t, family),")
	fmt.Fprintln(report, "  which kills the server when the test ends, pass or fail. The socket name carries the family.")
	if code != 0 {
		return code
	}
	return 1
}
