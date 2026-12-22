package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/logging"
)

// Which tmux calls ride the in-process client in direct.go, and what happens
// when it cannot carry one. The rule is that a caller never sees the
// difference: every read the direct client takes returns the bytes, error
// text and exit code a fork would have (direct_shape_test.go pins this
// against tmux run by hand), and anything it is not sure of forks exactly as
// before.

// directKillSwitch, set to 0, sends every tmux call back to a fork.
const directKillSwitch = "GATE_INBOX_TMUX_DIRECT"

// directVerbs are the commands the direct client may send. All of them only
// read, which is what makes a fork after a failed attempt safe: if the
// connection dropped after the server ran the command, running it again
// changes nothing. send-keys and every other write stay on the fork or the
// control pipe they use today.
var directVerbs = map[string]bool{
	"capture-pane":     true, // with -p only: without it the capture goes into a paste buffer
	"display-message":  true, // with -p only: without it the message goes to a client's status line
	"has-session":      true,
	"list-clients":     true,
	"list-panes":       true,
	"list-sessions":    true,
	"list-windows":     true,
	"show-environment": true,
	"show-options":     true,
}

// directVersions are the server versions the parity tests run against: 3.4 in
// CI's test job, and every other one in tmux-direct.yml, which builds it from
// its release. TestEveryDirectVersionIsTestedInCI keeps this list and those
// jobs the same. A server of another version may lay out an identify message
// differently, and the cost of guessing wrong is fatalx() in the server, which
// ends every pane on it; so any other version forks until it has been tested
// and added. 3.8 stays out: its server sends MSG_WRITE_DONE, which this
// client does not speak.
var directVersions = map[string]bool{
	"3.4":  true,
	"3.5":  true,
	"3.5a": true,
	"3.6":  true,
	"3.6a": true,
	"3.6b": true,
	"3.7":  true,
	"3.7a": true,
	"3.7b": true,
	"3.7c": true,
}

// directBackoff is how long a server whose connection failed mid-exchange
// gets forks instead. It matches captureBackoff: long enough that a broken
// server costs one warning and not one per read, short enough that a
// recovered one is back on the cheap path within a few poll passes.
const directBackoff = 15 * time.Second

// directSocket is what this process knows about one server's socket. It is
// keyed by the identity of the socket file (inode and mtime), because a
// restarted server binds a new file at the same path and may be another
// version: anything learned from the old one is dropped when the file
// changes.
type directSocket struct {
	mu sync.Mutex
	directServer
}

// directServer is what directSocket learned about the server behind one
// socket file, dropped whole when the file changes.
type directServer struct {
	ino      uint64
	mtime    time.Time
	version  string    // "" until a probe answers
	probing  bool      // a probe is in flight; reads fork rather than queue behind it
	forkOnly bool      // the server refused the protocol; fork until the socket changes
	until    time.Time // fork until then after a failed exchange
}

var directSockets sync.Map // socket path -> *directSocket

// directArgv is the command list in full when the direct client may carry
// it, and ok false when full has to fork.
//
// full must be `-L <socket> <command...>` and nothing else: a -S, -f or other
// server flag is a form this client was not tested with. Each command in the
// list, split on tmux's ";" separator, must be in directVerbs. An argument
// that ends in ";" is also a separator to tmux, so its next word is a
// command this check never saw; such a list forks.
func directArgv(full []string) (socket string, argv []string, ok bool) {
	if len(full) < 3 || full[0] != "-L" {
		return "", nil, false
	}
	argv = full[2:]
	start := 0
	for i := 0; i <= len(argv); i++ {
		if i < len(argv) && argv[i] != ";" {
			if strings.HasSuffix(argv[i], ";") {
				return "", nil, false
			}
			continue
		}
		command := argv[start:i]
		if len(command) == 0 || !directVerbs[command[0]] {
			return "", nil, false
		}
		if (command[0] == "display-message" || command[0] == "capture-pane") &&
			!slices.Contains(command[1:], "-p") {
			return "", nil, false
		}
		start = i + 1
	}
	return full[1], argv, true
}

// directResult is one command list's answer over the direct client.
type directResult struct {
	out, errOut []byte // errOut is nil for a combined read: both streams are in out
	exit        int
}

// err is the error a fork of the same command returns: nil on exit 0, else
// one that reads "exit status N" like exec's.
func (r directResult) err() error {
	if r.exit == 0 {
		return nil
	}
	return &directExitError{code: r.exit, stderr: r.errOut}
}

// directExitError is exec.ExitError for a command the direct client ran:
// exec.ExitError wraps an os.ProcessState and cannot be built without a
// process. It keeps the two things callers read from one, the message and
// the stderr behind stderrOf.
type directExitError struct {
	code   int
	stderr []byte
}

func (e *directExitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// ExitCode is exec.ExitError's, so a caller asking for the code gets it from
// either.
func (e *directExitError) ExitCode() int { return e.code }

// directRead runs full over the direct client when it may, and reports ok
// false when the caller has to fork full instead: a command or server form
// directArgv refuses, the kill switch, a server with no socket file, of an
// untested version or backing off, or an exchange that failed. Only a
// deadline ends a call here without a fork, with ok true and ctx.Err() set
// for the caller to report the way it reports a killed fork.
func (d *Driver) directRead(ctx context.Context, full []string, combined bool) (directResult, bool) {
	if os.Getenv(directKillSwitch) == "0" {
		return directResult{}, false
	}
	socket, argv, ok := directArgv(full)
	if !ok {
		return directResult{}, false
	}
	path := socketPathFromEnv(socket)
	if !d.directReady(ctx, socket, path) {
		return directResult{}, false
	}
	stdout, stderr, exit, err := runDirect(ctx, path, argv, directEnv(), combined)
	if err == nil {
		notePaneArgs(full)
		countDirect(full)
		return directResult{out: stdout, errOut: stderr, exit: exit}, true
	}
	if ctx.Err() != nil {
		notePaneArgs(full)
		countDirect(full)
		return directResult{exit: -1}, true
	}
	directFailed(path, err)
	return directResult{}, false
}

// directReady is whether the server at path is one the direct client may
// talk to now, probing its version by fork the first time this process
// meets that server.
func (d *Driver) directReady(ctx context.Context, socket, path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		// No socket file: the fork prints tmux's own "no server" complaint,
		// which noServer's readers depend on word for word.
		return false
	}
	var ino uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ino = uint64(st.Ino)
	}
	value, _ := directSockets.LoadOrStore(path, &directSocket{})
	state := value.(*directSocket)

	state.mu.Lock()
	if state.ino != ino || !state.mtime.Equal(info.ModTime()) {
		state.directServer = directServer{ino: ino, mtime: info.ModTime()}
	}
	switch {
	case state.forkOnly, state.probing, time.Now().Before(state.until):
		state.mu.Unlock()
		return false
	case state.version != "":
		ready := directVersions[state.version]
		state.mu.Unlock()
		return ready
	}
	state.probing = true
	state.mu.Unlock()

	version, err := d.probeVersion(ctx, socket)

	state.mu.Lock()
	defer state.mu.Unlock()
	state.probing = false
	if state.ino != ino || !state.mtime.Equal(info.ModTime()) {
		// The server changed under the probe; the next read probes again.
		return false
	}
	if err != nil {
		state.until = time.Now().Add(directBackoff)
		return false
	}
	state.version = version
	return directVersions[version]
}

// probeVersion asks a server its version the way every read used to ask it
// anything: by fork. It is the one message sent to a server before its
// version is known, and a forked client is the one that is right for any
// version.
func (d *Driver) probeVersion(ctx context.Context, socket string) (string, error) {
	full := []string{"-L", socket, "display-message", "-p", "#{version}"}
	start := time.Now()
	countExec(full)
	cmd := d.commandContext(ctx, full...)
	cmd.WaitDelay = killGrace
	out, err := cmd.Output()
	logTmux(full, start, err, stderrOf(err), viaFork)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// directFailed records an exchange that ended without an answer, and decides
// how long the server at path gets forks for it.
func directFailed(path string, err error) {
	if errors.Is(err, errDirectTooLong) || errors.Is(err, errDirectArgument) {
		// The command, not the server: the next one may fit.
		return
	}
	value, ok := directSockets.Load(path)
	if !ok {
		return
	}
	state := value.(*directSocket)
	refused := errors.Is(err, errDirectVersion) || errors.Is(err, errDirectUnsupported)
	state.mu.Lock()
	if refused {
		state.forkOnly = true
	} else {
		state.until = time.Now().Add(directBackoff)
	}
	state.mu.Unlock()
	// A socket file that outlived its server is not a fault worth a
	// warning: the fork reports it in tmux's words, and a new server binds
	// a new file, which clears the backoff.
	if errors.Is(err, errDirectNoServer) || !logging.Enabled(logging.LevelWarn) {
		return
	}
	backoff := directBackoff.String()
	if refused {
		backoff = "until the server restarts"
	}
	logging.Warn("tmux direct client failed; reads to this server fork instead",
		"socket", path, "err", err.Error(), "for", backoff)
}

// directEnvKeys are the variables a read depends on: TMUX and TMUX_PANE
// resolve a command with no -t, TMUX and the locale decide whether tmux may
// send the client UTF-8, and TERM is the client's terminal. The fork sends
// the server its whole environment; for a read nothing else is consulted, and
// direct_test.go checks the answers match.
var directEnvKeys = []string{"TMUX", "TMUX_PANE", "LC_ALL", "LC_CTYPE", "LANG", "TERM"}

// directEnv is the board's environment cut to directEnvKeys, and never a
// board secret even if one were named like them, for the same reason
// commandContext strips those from a fork.
func directEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if slices.Contains(directEnvKeys, key) && !slices.Contains(envname.BoardSecrets, key) {
			env = append(env, kv)
		}
	}
	return env
}
