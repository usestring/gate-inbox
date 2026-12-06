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
	// Started is when the server started, or the zero time when it did not
	// say. A server about as old as the run was started by the package's own
	// setup, and a young one by a test.
	Started time.Time
	// Panes, Clients and Env describe what is holding it up and who started it,
	// one line each. They are filled in only for a report, since nothing else
	// reads them.
	Panes   []string
	Clients []string
	Env     []string
}

// processStart is when this test binary started, so a report can say how old a
// leaked server is next to how long the run lasted.
var processStart = time.Now()

// leakEnvPrefixes picks the variables a report prints from a leaked server's
// environment: the ones this suite sets, which say how its process was started,
// and none of the rest.
var leakEnvPrefixes = []string{"GATE_INBOX_", "GI_TEST_"}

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
	out, err := exec.CommandContext(ctx, "tmux", "-S", path, "list-sessions", "-F", "#{pid} #{start_time} #{session_name}").Output()
	if ctx.Err() != nil {
		return LeakedServer{}, true
	}
	if err != nil {
		return LeakedServer{}, false
	}
	var server LeakedServer
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 {
			continue
		}
		if n, err := strconv.Atoi(fields[0]); err == nil {
			server.PID = n
		}
		if sec, err := strconv.ParseInt(fields[1], 10, 64); err == nil && sec > 0 {
			server.Started = time.Unix(sec, 0)
		}
		server.Sessions = append(server.Sessions, fields[2])
	}
	sort.Strings(server.Sessions)
	return server, true
}

// describe fills in what is holding a leaked server up: the command each pane
// started with, the directory it sits in, and each client attached. A test that
// builds its panes in t.TempDir() leaves that directory's name, which carries
// the test's own name, in the report. The environment says which process
// started the server: a tmux server's global environment is the environment of
// the first client, so the variables this suite sets for its child processes
// are there to read. It asks the server, and gives up on a server that does not
// answer, so a hung one is still reported without it.
func describe(path string, server *LeakedServer) {
	ask := func(args ...string) []string {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", append([]string{"-S", path}, args...)...).Output()
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	for _, line := range ask("list-panes", "-a", "-F", "#{session_name}: #{pane_current_command} (started with #{pane_start_command}) in #{pane_current_path}") {
		if line != "" {
			server.Panes = append(server.Panes, line)
		}
	}
	for _, line := range ask("show-environment", "-g") {
		for _, prefix := range leakEnvPrefixes {
			if strings.HasPrefix(line, prefix) {
				server.Env = append(server.Env, line)
				break
			}
		}
	}
	for _, line := range ask("list-clients", "-F", "pid #{client_pid} on #{client_session}, control mode #{client_control_mode}") {
		if line != "" {
			server.Clients = append(server.Clients, line)
		}
	}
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
		describe(filepath.Join(privateDir, fmt.Sprintf("tmux-%d", os.Getuid()), l.Socket), &l)
		age := ""
		if !l.Started.IsZero() {
			age = ", up " + time.Since(l.Started).Round(time.Second).String()
		}
		fmt.Fprintf(report, "  %s (pid %d%s) still holds sessions %v\n", l.Socket, l.PID, age, l.Sessions)
		for _, pane := range l.Panes {
			fmt.Fprintf(report, "      pane %s\n", pane)
		}
		for _, client := range l.Clients {
			fmt.Fprintf(report, "      client %s\n", client)
		}
		for _, env := range l.Env {
			fmt.Fprintf(report, "      env %s\n", env)
		}
	}
	fmt.Fprintf(report, "  The tests ran for %s.\n", time.Since(processStart).Round(time.Second))
	fmt.Fprintln(report, "  A test that starts a server must end it: take the socket from tmuxtest.Socket(t, family),")
	fmt.Fprintln(report, "  which kills the server when the test ends, pass or fail. The socket name carries the family.")
	if code != 0 {
		return code
	}
	return 1
}
