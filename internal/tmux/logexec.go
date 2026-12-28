package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/tmuxguard"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// Every tmux invocation in this package goes through one of the helpers
// below: a tmux failure's error text names neither the server it went to, nor
// how long it took, nor what tmux printed back, and that is most of what an
// "it did nothing" report needs.
//
// They are also where a read stops costing a process. Each helper offers the
// call to directRead first, which carries the reads it is sure of over an
// in-process client (directroute.go) and hands back everything else to fork
// exactly as before; what the caller gets back is the same either way.

// How a call reached tmux, for its span and log line.
const (
	viaFork   = "fork"
	viaDirect = "direct"
)

// forkTimeout bounds every tmux call that has no deadline of its own, and a
// control client's wait for its greeting. Each of those holds the attach
// gate, so without a bound one server that stopped answering held every other
// tmux call, and the board's event loop behind them, for as long as it liked.
// It is ScanTimeout for ScanTimeout's reason: a busy server has taken 3.1s to
// answer and still answered, and a shorter deadline fails a slow answer.
// A fork's pipes get as long again after it (see boundedCommand), so a call
// that times out returns within twice this.
const forkTimeout = ScanTimeout

// forkBudget is forkTimeout, or a test's override of it.
func (d *Driver) forkBudget() time.Duration {
	if d.forkTimeoutOverride > 0 {
		return d.forkTimeoutOverride
	}
	return forkTimeout
}

func (d *Driver) forkContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d.forkBudget())
}

// boundedCommand is a tmux fork that ctx's deadline ends.
//
// Output and CombinedOutput collect through a pipe, and Wait does not return
// while anything still holds its write end: a killed tmux's own children do,
// and so does the server, which a client hands its stdout and which lets go
// of it only once it gets round to the client having left -- on a busy
// server, well after a clean exit. grace caps that wait, so the deadline
// bounds the call rather than only the process. It runs from the kill or from
// a clean exit, whichever comes first, so too short a grace fails calls tmux
// answered.
func (d *Driver) boundedCommand(ctx context.Context, full []string, grace time.Duration) *exec.Cmd {
	cmd := d.commandContext(ctx, full...)
	cmd.WaitDelay = grace
	return cmd
}

// abandoned is a fork whose answer cannot be used: its deadline passed, or
// its pipe outlived the grace after a clean exit and was closed with the end
// of the answer possibly still unread.
func abandoned(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay)
}

func timedOut(start time.Time) error {
	return fmt.Errorf("%w after %s", ErrTimeout, took(start))
}

func (d *Driver) combined(full []string) ([]byte, error) {
	tmuxguard.Enforce(full)
	release, err := enterGateFor(full)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := d.forkContext()
	defer cancel()
	return d.combinedBounded(ctx, full, d.forkBudget())
}

// ErrTimeout marks a tmux call that was killed by its caller's deadline
// rather than answered. It is the one failure that carries no information
// about tmux's state at all: the server was not reached, so nothing may be
// concluded from what it did not say -- least of all that a session is gone.
// Callers that read absence as evidence check for it first.
var ErrTimeout = errors.New("tmux call timed out")

// combinedWithin is combined with a deadline on it. tmux's server is
// single-threaded, so a command aimed at a busy one queues behind whatever
// that server is already doing and nothing bounds the wait; a caller on a
// clock needs the call to end whether or not tmux got to it.
//
// The deadline is reported as ErrTimeout over an empty output, not as the
// "signal: killed" the kill itself produces, because a killed tmux prints
// nothing and several readers in this package take nothing for an answer.
func (d *Driver) combinedWithin(ctx context.Context, full []string) ([]byte, error) {
	tmuxguard.Enforce(full)
	return d.combinedBounded(ctx, full, killGrace)
}

// combinedBounded leaves the guard to its callers, which have each run it
// already: the guard resolves the socket directory's symlinks every time, so
// a second run over the same arguments repeats that work for nothing.
func (d *Driver) combinedBounded(ctx context.Context, full []string, grace time.Duration) ([]byte, error) {
	start := time.Now()
	var out []byte
	var err error
	via := viaDirect
	if res, ok := d.directRead(ctx, full, true); ok {
		out, err = res.out, res.err()
	} else {
		via = viaFork
		countExec(full)
		out, err = d.boundedCommand(ctx, full, grace).CombinedOutput()
	}
	if abandoned(ctx, err) {
		err = timedOut(start)
		out = nil
	}
	logTmux(full, start, err, out, via)
	return out, err
}

// killGrace is the grace a caller's own deadline gets (see boundedCommand).
// It is noise beside any deadline here; the price is that a server slow to
// let go of a client's stdout fails a call it answered, as ErrTimeout.
const killGrace = 100 * time.Millisecond

func (d *Driver) output(full []string) ([]byte, error) {
	tmuxguard.Enforce(full)
	release, err := enterGateFor(full)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := d.forkContext()
	defer cancel()
	start := time.Now()
	var out, stderr []byte
	via := viaDirect
	if res, ok := d.directRead(ctx, full, false); ok {
		out, err, stderr = res.out, res.err(), res.errOut
	} else {
		via = viaFork
		countExec(full)
		out, err = d.boundedCommand(ctx, full, d.forkBudget()).Output()
		// Output keeps stderr off the return value, so tmux's complaint is
		// only reachable through the exit error.
		stderr = stderrOf(err)
	}
	if abandoned(ctx, err) {
		out, err, stderr = nil, timedOut(start), nil
	}
	logTmux(full, start, err, stderr, via)
	return out, err
}

func stderrOf(err error) []byte {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.Stderr
	}
	var direct *directExitError
	if errors.As(err, &direct) {
		return direct.stderr
	}
	return nil
}

func (d *Driver) silent(full []string) error {
	tmuxguard.Enforce(full)
	release, err := enterGateFor(full)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := d.forkContext()
	defer cancel()
	start := time.Now()
	via := viaDirect
	// Combined, so the error carries no stderr: Run hands a fork's output
	// to nothing and its exit error has none either.
	if res, ok := d.directRead(ctx, full, true); ok {
		err = res.err()
	} else {
		via = viaFork
		countExec(full)
		err = d.boundedCommand(ctx, full, d.forkBudget()).Run()
	}
	if abandoned(ctx, err) {
		err = timedOut(start)
	}
	logTmux(full, start, err, nil, via)
	return err
}

// traceTmux records one tmux invocation as a span of its own.
//
// Every helper above funnels through logTmux, so this is the one place that
// sees all of them -- and what a tmux call costs has been the standing blind
// spot: a pass's phase total says a capture took ninety milliseconds without
// saying whether that was one slow server or forty ordinary calls.
//
// The argv is left out deliberately. A chained capture's command list runs to
// kilobytes, and carrying it on every span would cost more than the call it
// describes; the log line already has it for the failures that need it.
//
// A server with no session to answer for is recorded as the answer it is and
// not as an error: tmux exits 1 for it, and every reader behind noServer
// takes it for "nothing of mine is here" and carries on, so an ERROR there
// contradicts the code that read it. It contradicts it expensively, because
// the tail sampler keeps errored spans unconditionally and samples the rest
// at 1-in-50 -- on a box where managers come and go on private sockets these
// were 50 of one hour's 51 errored list-panes spans, crowding out the one
// real failure among them.
func traceTmux(full []string, start time.Time, err error, out []byte, via string) {
	if !tracing.Enabled() {
		return
	}
	socket, command := splitSocket(full)
	attrs := []tracing.Attr{
		{Key: "socket", Value: socket},
		{Key: "args", Value: len(command)},
		{Key: "transport", Value: via},
	}
	// Only a failure tmux explained this way. A timeout reports no output at
	// all (see combinedWithin), so it can never be mistaken for one of these
	// and stays the error it is.
	if err != nil && noServer(string(out)) {
		attrs = append(attrs, tracing.Attr{Key: "outcome", Value: "no-sessions"})
		err = nil
	} else if noSuchSession(full, err, out) {
		attrs = append(attrs, tracing.Attr{Key: "outcome", Value: "no-such-session"})
		err = nil
	}
	tracing.Record("tmux."+execVerb(full), start, time.Now(), err, attrs...)
}

func logTmux(full []string, start time.Time, err error, out []byte, via string) {
	traceTmux(full, start, err, out, via)
	answered := noSuchSession(full, err, out)
	// The guard asks about the level this call is about to write, not about
	// info: gating both branches on info would make "warn" and "error" --
	// the two settings a user picks to see only failures -- log nothing.
	if err != nil && !answered {
		if !logging.Enabled(logging.LevelWarn) {
			return
		}
		socket, command := splitSocket(full)
		logging.Warn("tmux command failed",
			"socket", socket,
			"cmd", strings.Join(command, " "),
			"via", via,
			"took", took(start),
			"err", err.Error(),
			"out", firstLine(out))
		return
	}
	// The routine record is debug, not info. Every pass runs tens of these,
	// and on the operator's board they were 98.1% of the log's records and
	// 98.5% of its bytes -- 17.7-23.1 MB/hour, an 8 MiB rotation plus a gzip
	// every 28 minutes. The disk is the smaller half: redaction runs in the
	// caller before the sink sees anything, at 1.3-2.8 MB/s, so a batched
	// capture's 5.7 KB argv spends milliseconds of poll-pass CPU on a line
	// nobody reads. A failure still warns, which is what the log is for, and
	// the span above still measures every call, which is what the cost of one
	// is now read from.
	if !logging.Enabled(logging.LevelDebug) {
		return
	}
	socket, command := splitSocket(full)
	attrs := []any{
		"socket", socket,
		"cmd", strings.Join(command, " "),
		"via", via,
		"took", took(start),
	}
	if answered {
		attrs = append(attrs, "answer", firstLine(out))
	}
	logging.Debug("tmux command", attrs...)
}

// noSuchSession is has-session saying no: tmux exits 1 and names the session
// it could not find. That is the answer Exists asked for, not a failed call,
// and Exists is asked about sessions that have ended all the time, so a
// warning here would bury the failures the log is kept for. Only that wording
// counts: a server that could not be reached says something else, and a call
// cut off by its deadline reports no output at all, so both still warn.
func noSuchSession(full []string, err error, out []byte) bool {
	if err == nil {
		return false
	}
	_, command := splitSocket(full)
	if len(command) == 0 || command[0] != "has-session" || slices.Contains(command, ";") {
		return false
	}
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == 1 &&
		bytes.HasPrefix(out, []byte("can't find session: "))
}

// splitSocket names the server a command went to. tmux takes -L before the
// command word, so the socket is the front of the argument list rather than
// anything the caller passed.
func splitSocket(full []string) (string, []string) {
	if len(full) >= 2 && full[0] == "-L" {
		return full[1], full[2:]
	}
	return "", full
}

func took(start time.Time) string {
	return time.Since(start).Round(time.Microsecond).String()
}

// firstLine keeps a failure's message without dragging a whole pane's worth
// of tmux output into the record.
func firstLine(out []byte) string {
	text := strings.TrimSpace(string(out))
	if line, _, cut := strings.Cut(text, "\n"); cut {
		return line
	}
	return text
}

// command is tmux run with args, from the board's environment without the
// board's own credentials. A tmux client that finds no server starts one,
// and the server keeps the client's environment for good: in its global
// environment, which every pane starts from, and in its own environ, which
// its panes' processes can read as their parent's. So a server the board
// starts never holds them, and neither can anything running under it.
func (d *Driver) command(args ...string) *exec.Cmd {
	return d.commandContext(context.Background(), args...)
}

func (d *Driver) commandContext(ctx context.Context, args ...string) *exec.Cmd {
	return d.tmuxCommand(ctx, append([]string{utf8Client}, args...))
}

// utf8Client has tmux send this client UTF-8 whatever the locale. Without a
// UTF-8 locale and outside tmux, tmux prints each tab and non-ASCII byte in a
// read as "_", and the board splits its reads on tabs. It is a client flag,
// so the environment a server or its panes start from is unchanged.
const utf8Client = "-u"

// terminalCommand is command for a client that draws on the operator's
// terminal, which keeps tmux's own rule: forcing UTF-8 there would send it to
// a terminal the locale says cannot show it.
func (d *Driver) terminalCommand(args ...string) *exec.Cmd {
	return d.tmuxCommand(context.Background(), args)
}

func (d *Driver) tmuxCommand(ctx context.Context, args []string) *exec.Cmd {
	notePaneArgs(args)
	cmd := exec.CommandContext(ctx, d.bin, args...)
	cmd.Env = withoutBoardSecrets(os.Environ())
	// Every fork, control client and anchor goes through here. With its
	// TMUX_TMPDIR gone, tmux would reach the operator's server instead of
	// failing, so the command fails before it starts.
	if err := tmuxguard.SocketDirErr(); err != nil {
		cmd.Err = err
	}
	return cmd
}

// withoutBoardSecrets is environ without envname.BoardSecrets.
func withoutBoardSecrets(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(envname.BoardSecrets, key) {
			kept = append(kept, entry)
		}
	}
	return kept
}
