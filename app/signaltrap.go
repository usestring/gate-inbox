package app

import (
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/procsnap"
	"golang.org/x/sys/unix"
)

// hangupProbe is how long a hung-up process watches its tmux server. A
// server being killed hangs up every pane before it exits, so it is gone
// within this; a server that outlives it closed only the one pane.
const hangupProbe = 300 * time.Millisecond

// takeSnapshot starts a process-table snapshot in logDir and returns its path
// for the log line that reports the signal, or "" when none was started. The
// sender's pid is out of reach without cgo; what was running when the signal
// landed is the evidence left.
func takeSnapshot(logDir, reason string) string {
	path, err := procsnap.Take(logDir, reason)
	if err != nil {
		logging.Warn("could not take a process snapshot", "reason", reason, logging.Err(err))
		return ""
	}
	return path
}

// terminalLive reports whether this process has a controlling terminal that
// still works. Closing the pane, window or tmux server it runs in hangs the
// terminal up; a SIGHUP sent with kill leaves it working. A hung-up terminal
// refuses even an empty write, which reads and writes nothing on a live one.
// A process outside the terminal's foreground group counts its terminal as
// live without that write: under stty tostop, the write would stop it.
func terminalLive() bool {
	fd, err := syscall.Open("/dev/tty", syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	if foreground, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err == nil && foreground != syscall.Getpgrp() {
		return true
	}
	_, err = syscall.Write(fd, nil)
	return err == nil
}

// hangupSource names what sent a SIGHUP to a process that did or did not
// have a terminal when it started: another process, the tmux server dying,
// its one pane closing, or a terminal outside tmux closing. It waits up to
// probe only for a closed pane, to see whether its server goes too.
func hangupSource(tmuxEnv string, hadTerminal bool, probe time.Duration) string {
	if !hadTerminal || terminalLive() {
		return "signal from a process"
	}
	server := serverPIDOf(tmuxEnv)
	if server <= 0 {
		return "terminal closed"
	}
	deadline := time.Now().Add(probe)
	for {
		if errors.Is(syscall.Kill(server, 0), syscall.ESRCH) {
			return "tmux server gone"
		}
		if time.Now().After(deadline) {
			return "pane closed"
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// serverPIDOf reads the server pid from a pane's TMUX variable, which is
// "socket path,server pid,session index".
func serverPIDOf(tmuxEnv string) int {
	fields := strings.Split(tmuxEnv, ",")
	if len(fields) < 3 {
		return 0
	}
	pid, err := strconv.Atoi(fields[len(fields)-2])
	if err != nil {
		return 0
	}
	return pid
}

// sideExit writes to the board's log what ends a gate-inbox process that runs
// beside the board: a session's stdio MCP server or the shared one. They log
// nothing else, so without it one killed from outside leaves no trace. A
// signal is logged with a process snapshot and then re-raised, so the
// process still dies of it as its parent expects.
type sideExit struct {
	role        string
	session     string
	parent      int
	hadTerminal bool
	sigs        chan os.Signal
	done        chan struct{}
	exited      chan struct{}
	caught      atomic.Bool
}

func watchSideExit(role, session string) *sideExit {
	w := &sideExit{
		role:        role,
		session:     session,
		parent:      os.Getppid(),
		hadTerminal: terminalLive(),
		sigs:        make(chan os.Signal, 1),
		done:        make(chan struct{}),
		exited:      make(chan struct{}),
	}
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		// One the process was started ignoring, as nohup does, stays
		// ignored: caught here and re-raised, it would kill.
		if !signal.Ignored(sig) {
			signal.Notify(w.sigs, sig)
		}
	}
	go w.catch()
	return w
}

func (w *sideExit) catch() {
	defer close(w.exited)
	var sig syscall.Signal
	select {
	case <-w.done:
		return
	case got := <-w.sigs:
		sig = got.(syscall.Signal)
		w.caught.Store(true)
	}
	name := unix.SignalName(sig)
	if logger, logDir := openBoardLog(); logger.Enabled(logging.LevelWarn) {
		args := []any{"signal", name, "pid", os.Getpid(), "ppid", os.Getppid(), "session", w.session,
			"snapshot", takeSnapshot(logDir, w.role+" "+name)}
		if sig == syscall.SIGHUP {
			args = append(args, "source", hangupSource(os.Getenv("TMUX"), w.hadTerminal, hangupProbe))
		}
		logger.Log(logging.LevelWarn, w.role+" signalled; exiting", args...)
		_ = logger.Close()
	}
	signal.Reset(sig)
	_ = syscall.Kill(os.Getpid(), sig)
}

// stop takes the signal handler down, leaving every signal its default. A
// signal already caught is seen through first, so the process dies of it
// rather than exiting as though none had come.
func (w *sideExit) stop() {
	signal.Stop(w.sigs)
	close(w.done)
	<-w.exited
}

// stdinClosed logs an exit on end of input: the session closed the server,
// or died. Without it, a server that exits on its own leaves no line, as
// one killed outright does. Called after stop, it logs nothing for a
// server already dying of a signal that came as its input closed.
func (w *sideExit) stdinClosed() {
	if w.caught.Load() {
		return
	}
	parent := "alive"
	if os.Getppid() != w.parent {
		parent = "gone"
	}
	w.log(logging.LevelInfo, w.role+" exiting", "cause", "stdin closed", "parent", parent,
		"pid", os.Getpid(), "ppid", w.parent, "session", w.session)
}

func (w *sideExit) log(level slog.Level, msg string, args ...any) {
	logger, _ := openBoardLog()
	logger.Log(level, msg, args...)
	_ = logger.Close()
}

// openBoardLog opens the board's log from another gate-inbox process, which
// otherwise logs nothing: only the board opens it. It returns the logs
// directory too, for a snapshot to go beside the log. A nil logger, for a
// log that cannot be opened, drops every line.
func openBoardLog() (*logging.Logger, string) {
	opts, err := logOptions()
	if opts.Path == "" {
		return nil, ""
	}
	if err != nil {
		opts.Level = logging.LevelInfo
	}
	logger, err := logging.Open(opts)
	if err != nil {
		return nil, ""
	}
	return logger, filepath.Dir(opts.Path)
}
