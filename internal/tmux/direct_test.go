package tmux

// The direct client against a real tmux on a private socket: which calls it
// carries and which it hands back to a fork, that every way out of it lands
// on the fork's answer, and that its replies match a fork's byte for byte in
// the environments the board runs in. direct_shape_test.go pins the helpers'
// results; these pin the routing under them.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// directTestServer is readServer for a test of the direct path itself: it skips
// when the server is a version the direct client does not talk to, which is
// every case below except the one asserting exactly that.
func directTestServer(t *testing.T, name string, n int) (*Driver, string, []string) {
	t.Helper()
	requireTmux(t)
	d, socket, panes := readServer(t, name, n, t.TempDir())
	version, err := d.probeVersion(context.Background(), socket)
	if err != nil {
		t.Fatal(err)
	}
	if !directVersions[version] {
		t.Skipf("tmux %s: the direct client only talks to %v", version, directVersions)
	}
	return d, socket, panes
}

// counted is the fork and direct counts one function costs, by verb.
func counted(f func()) (forks, direct map[string]int64) {
	ResetExecCounts()
	f()
	return ExecCounts(), DirectCounts()
}

func TestDirectArgvTakesOnlyReads(t *testing.T) {
	for _, tc := range []struct {
		name string
		full []string
		want bool
	}{
		{"display with -p", []string{"-L", "s", "display-message", "-p", "-t", "%1", "#{pane_id}"}, true},
		{"display without -p", []string{"-L", "s", "display-message", "-t", "%1", "hello"}, false},
		{"list-panes", []string{"-L", "s", "list-panes", "-a", "-F", "#{pane_id}"}, true},
		{"has-session", []string{"-L", "s", "has-session", "-t", "=gi_x"}, true},
		{"a list of reads", []string{"-L", "s", "display-message", "-p", "a", ";", "list-sessions"}, true},
		{"a write after a read", []string{"-L", "s", "display-message", "-p", "a", ";", "kill-session", "-t", "x"}, false},
		{"send-keys", []string{"-L", "s", "send-keys", "-t", "%1", "hi", "Enter"}, false},
		{"set-option", []string{"-L", "s", "set-option", "-g", "status", "off"}, false},
		{"kill-session", []string{"-L", "s", "kill-session", "-t", "x"}, false},
		{"capture with -p", []string{"-L", "s", "capture-pane", "-p", "-e", "-t", "%1"}, true},
		{"capture without -p", []string{"-L", "s", "capture-pane", "-t", "%1"}, false},
		{"a capture chain", []string{"-L", "s", "capture-pane", "-p", "-t", "%1", ";", "display-message", "-p", "sep", ";", "capture-pane", "-p", "-t", "%2"}, true},
		{"a chain with a buffer capture", []string{"-L", "s", "capture-pane", "-p", "-t", "%1", ";", "capture-pane", "-t", "%2"}, false},
		// tmux reads a trailing ";" on an argument as a separator, so the
		// word after it is a command this check would not have seen.
		{"a trailing semicolon", []string{"-L", "s", "list-panes;", "kill-server"}, false},
		{"an escaped separator", []string{"-L", "s", "list-panes", "\\;", "kill-server"}, false},
		{"an empty command", []string{"-L", "s", "list-panes", ";", ";", "list-sessions"}, false},
		{"a list ending in a separator", []string{"-L", "s", "list-panes", ";"}, false},
		{"a path-addressed server", []string{"-S", "/tmp/x", "list-panes"}, false},
		{"a config file", []string{"-f", "/dev/null", "-L", "s", "list-panes"}, false},
		{"a server flag after -L", []string{"-L", "s", "-u", "list-panes"}, false},
		{"no command", []string{"-L", "s"}, false},
		{"an alias", []string{"-L", "s", "lsp"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, ok := directArgv(tc.full); ok != tc.want {
				t.Fatalf("directArgv(%q) ok = %v, want %v", tc.full, ok, tc.want)
			}
		})
	}
}

// The reads the board makes go over the direct client once the server has
// been asked its version, and everything else forks as before.
func TestReadsRideTheDirectClient(t *testing.T) {
	d, socket, panes := directTestServer(t, "droute", 2)
	directSockets.Delete(socketPathFromEnv(socket))

	forks, direct := counted(func() {
		mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_id}")
	})
	if forks["display-message"] != 1 || direct["display-message"] != 1 {
		t.Fatalf("first read on a server: forks %v, direct %v; want the version probe forked and the read direct", forks, direct)
	}

	forks, direct = counted(func() {
		for range 5 {
			mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_current_path}")
			mustOutput(t, d, "list-panes", "-a", "-F", "#{session_name} #{pane_pid}")
			if !d.Exists("droute00") || d.Exists("droute-missing") {
				t.Fatal("Exists answered wrong")
			}
		}
	})
	if sum(forks) != 0 {
		t.Fatalf("reads forked %v, want none", forks)
	}
	if direct["display-message"] != 5 || direct["list-panes"] != 5 || direct["has-session"] != 10 {
		t.Fatalf("direct counts %v, want display-message 5, list-panes 5, has-session 10", direct)
	}

	forks, direct = counted(func() {
		if _, err := d.combined(d.args("set-option", "-t", "gi_droute00", "@gi-direct", "1")); err != nil {
			t.Fatal(err)
		}
		if _, err := d.combined(d.args("send-keys", "-t", panes[1], "")); err != nil {
			t.Fatal(err)
		}
	})
	if forks["set-option"] != 1 || forks["send-keys"] != 1 || sum(direct) != 0 {
		t.Fatalf("writes: forks %v, direct %v; want both forked", forks, direct)
	}
}

func sum(counts map[string]int64) int64 {
	var n int64
	for _, c := range counts {
		n += c
	}
	return n
}

func TestTheKillSwitchForksEveryRead(t *testing.T) {
	d, _, panes := directTestServer(t, "dkill", 1)
	t.Setenv(directKillSwitch, "0")
	forks, direct := counted(func() {
		mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_id}")
	})
	if forks["display-message"] != 1 || sum(direct) != 0 {
		t.Fatalf("with %s=0: forks %v, direct %v; want the read forked", directKillSwitch, forks, direct)
	}
}

// A server of a version the parity tests have not covered is never sent an
// identify message, and is not asked its version again on every read.
func TestAnUntestedVersionForks(t *testing.T) {
	d, socket, panes := directTestServer(t, "dversion", 1)
	mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_id}")
	state := directStateOf(t, socket)
	state.mu.Lock()
	state.version = "9.9"
	state.mu.Unlock()
	forks, direct := counted(func() {
		for range 3 {
			mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_id}")
		}
	})
	if forks["display-message"] != 3 || sum(direct) != 0 {
		t.Fatalf("on tmux 9.9: forks %v, direct %v; want 3 forks and no probe", forks, direct)
	}
}

func directStateOf(t *testing.T, socket string) *directSocket {
	t.Helper()
	value, ok := directSockets.Load(socketPathFromEnv(socket))
	if !ok {
		t.Fatalf("no direct state for %s", socket)
	}
	return value.(*directSocket)
}

// A failed exchange backs that server off to forks for a while, a refused
// protocol until it restarts, and a restart clears both.
func TestAFailedExchangeForksUntilTheServerChanges(t *testing.T) {
	d, socket, panes := directTestServer(t, "dfail", 1)
	path := socketPathFromEnv(socket)
	read := func() { mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_id}") }
	read()

	for _, failure := range []error{errDirectLost, errDirectVersion} {
		directFailed(path, failure)
		forks, direct := counted(read)
		if forks["display-message"] != 1 || sum(direct) != 0 {
			t.Fatalf("after %v: forks %v, direct %v; want the read forked", failure, forks, direct)
		}
		state := directStateOf(t, socket)
		state.mu.Lock()
		state.until, state.forkOnly = time.Time{}, false
		state.mu.Unlock()
		if _, direct := counted(read); direct["display-message"] != 1 {
			t.Fatalf("after clearing %v: direct %v, want the read direct again", failure, direct)
		}
	}

	// A command too long for one message says nothing about the server.
	directFailed(path, errDirectTooLong)
	if _, direct := counted(read); direct["display-message"] != 1 {
		t.Fatalf("after a too-long command: direct %v, want the next read direct", direct)
	}

	// A restarted server binds a new socket file, which is a new server to
	// probe, whatever was known about the old one.
	directFailed(path, errDirectVersion)
	pid := serverPID(t, d, socket)
	if err := tmuxOn(socket, "kill-server").Run(); err != nil {
		t.Fatal(err)
	}
	// kill-server returns before the server has gone, and a server started
	// on the path while the old one is still exiting dies at once ("server
	// exited unexpectedly"); wait it out.
	waitExited(t, pid)
	if err := d.Create("dfail-again", t.TempDir(), "", nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	// Create may have read the new server already, and the probe with it.
	forks, direct := counted(func() { mustOutput(t, d, "list-sessions", "-F", "#{session_name}") })
	if forks["display-message"] > 1 || direct["list-sessions"] != 1 {
		t.Fatalf("after a restart: forks %v, direct %v; want at most the probe forked and the read direct", forks, direct)
	}
}

// waitExited waits for the server process pid to exit.
func waitExited(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; {
		if time.Now().After(deadline) {
			t.Fatal("server did not die")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A socket file whose server was killed outright refuses the connection; the
// read forks and reports tmux's own words for it.
func TestAStaleSocketFileForks(t *testing.T) {
	d, socket, _ := directTestServer(t, "dstale", 1)
	pid := serverPID(t, d, socket)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitExited(t, pid)
	if _, err := os.Stat(socketPathFromEnv(socket)); err != nil {
		t.Skipf("the socket file went with the server: %v", err)
	}
	full := d.args("list-sessions")
	checkReadHelpers(t, d, full)
	out, _ := d.combined(full)
	if !noServer(string(out)) {
		t.Fatalf("a stale socket said %q, which noServer does not recognise", out)
	}
}

// combinedWithin's deadline ends a direct read as it ends a fork, on a
// server this process has not met (the version probe is what waits) and on
// one it has.
func TestADirectReadEndsAtItsDeadline(t *testing.T) {
	d, socket, _ := directTestServer(t, "ddeadline", 1)
	path := socketPathFromEnv(socket)
	pid := serverPID(t, d, socket)
	stopped := false
	t.Cleanup(func() {
		if stopped {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
	})
	full := d.args("list-panes", "-a", "-F", "#{pane_id}")
	for _, warm := range []bool{false, true} {
		directSockets.Delete(path)
		if warm {
			if _, direct := counted(func() { _, _ = d.combined(full) }); direct["list-panes"] != 1 {
				t.Fatalf("warm-up read did not go direct: %v", direct)
			}
		}
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		stopped = true
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		var out []byte
		var err error
		_, direct := counted(func() { out, err = d.combinedWithin(ctx, full) })
		took := time.Since(start)
		cancel()
		if !errors.Is(err, ErrTimeout) || out != nil {
			t.Fatalf("warm=%v: got %q, %v; want ErrTimeout over no output", warm, out, err)
		}
		if took > 2*time.Second {
			t.Fatalf("warm=%v: a 300ms deadline took %s", warm, took)
		}
		if warm && direct["list-panes"] != 1 {
			t.Fatalf("warm read was not the direct client's: %v", direct)
		}
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		stopped = false
	}
	if after := serverPID(t, d, socket); after != pid {
		t.Fatalf("server pid %d -> %d", pid, after)
	}
}

// lateContext reports a deadline that its Done keeps only later, which is the
// order a loaded machine can run a context's timer and a connection's in.
type lateContext struct {
	context.Context
	deadline time.Time
}

func (c lateContext) Deadline() (time.Time, bool) { return c.deadline, true }

// A read ended by its deadline is a deadline, even when the connection could
// time out before ctx reports done. Read as a lost server, it backs the server
// off onto forks for directBackoff and forks the read it was timing.
func TestADeadlineIsNotALostServer(t *testing.T) {
	d, socket, _ := directTestServer(t, "dlate", 1)
	pid := serverPID(t, d, socket)
	full := d.args("list-panes", "-a", "-F", "#{pane_id}")
	directSockets.Delete(socketPathFromEnv(socket))
	if _, direct := counted(func() { _, _ = d.combined(full) }); direct["list-panes"] != 1 {
		t.Fatalf("warm-up read did not go direct: %v", direct)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	late := lateContext{Context: ctx, deadline: time.Now().Add(100 * time.Millisecond)}
	var err error
	_, direct := counted(func() { _, err = d.combinedWithin(late, full) })
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v, want ErrTimeout", err)
	}
	if direct["list-panes"] != 1 {
		t.Fatalf("the read went to a fork after its deadline: direct %v", direct)
	}
	state := directStateOf(t, socket)
	state.mu.Lock()
	until := state.until
	state.mu.Unlock()
	if !until.IsZero() {
		t.Fatalf("a deadline backed the server off until %s", until.Format(time.StampMilli))
	}
}

// Each read is its own connection and its own client on the server, so
// concurrent callers cannot cross replies.
func TestConcurrentDirectReadsKeepTheirOwnReplies(t *testing.T) {
	d, _, panes := directTestServer(t, "dconc", 2)
	want := map[string][]byte{}
	for _, pane := range panes {
		want[pane] = mustOutput(t, d, "display-message", "-p", "-t", pane, "#{pane_id} #{pane_pid} #{pane_current_path}")
	}
	ResetExecCounts()
	errs := make(chan error, 32)
	for g := range 32 {
		pane := panes[g%len(panes)]
		go func() {
			for range 50 {
				out, err := d.output(d.args("display-message", "-p", "-t", pane, "#{pane_id} #{pane_pid} #{pane_current_path}"))
				if err == nil && !bytes.Equal(out, want[pane]) {
					err = fmt.Errorf("pane %s answered %q, want %q", pane, out, want[pane])
				}
				if err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range 32 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := DirectCounts()["display-message"]; got != 32*50 {
		t.Fatalf("direct display-message = %d, want %d (forks %v)", got, 32*50, ExecCounts())
	}
}

// runDirect against a fork of the same argv, in each environment the board
// runs a read from, and with only directEnvKeys sent: the fork gets the whole
// environment, the direct client the cut one, and they must agree.
func TestDirectMatchesAFork(t *testing.T) {
	d, socket, panes := directTestServer(t, "dparity", 2)
	path := socketPathFromEnv(socket)
	base := withoutBoardSecrets(tmuxtest.Environ())
	envs := []struct {
		name string
		env  []string
	}{
		{"utf8", withEnv(base, "LC_ALL", "LC_CTYPE", "LANG=C.UTF-8", "TMUX", "TMUX_PANE")},
		{"C", withEnv(base, "LC_ALL", "LC_CTYPE", "LANG=C", "TMUX", "TMUX_PANE")},
		{"no locale, no TERM", withEnv(base, "LC_ALL", "LC_CTYPE", "LANG", "TERM", "TMUX", "TMUX_PANE")},
		{"LC_ALL wins", withEnv(base, "LC_ALL=C", "LC_CTYPE=C.UTF-8", "LANG=C.UTF-8", "TMUX", "TMUX_PANE")},
		{"in a pane", withEnv(base, "LC_ALL", "LC_CTYPE", "LANG=C", "TMUX="+path+",1,0", "TMUX_PANE="+panes[1])},
	}
	for _, env := range envs {
		var cut []string
		for _, kv := range env.env {
			if key, _, _ := strings.Cut(kv, "="); slices.Contains(directEnvKeys, key) {
				cut = append(cut, kv)
			}
		}
		for _, tc := range readCases(panes, "gi_dparity00") {
			t.Run(env.name+"/"+tc.name, func(t *testing.T) {
				fOut, fErr, fExit := forkRun(d.bin, socket, env.env, tc.argv)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				dOut, dErr, dExit, err := runDirect(ctx, path, tc.argv, cut, false)
				if err != nil {
					t.Fatalf("direct: %v", err)
				}
				if !bytes.Equal(fOut, dOut) || !bytes.Equal(fErr, dErr) || fExit != dExit {
					t.Errorf("fork %q / %q / %d\ndirect %q / %q / %d", fOut, fErr, fExit, dOut, dErr, dExit)
				}
			})
		}
	}
	t.Run("too long", func(t *testing.T) {
		_, _, _, err := runDirect(context.Background(), path, []string{"display-message", "-p", strings.Repeat("x", 17000)}, base, false)
		if !errors.Is(err, errDirectTooLong) {
			t.Fatalf("direct: %v, want errDirectTooLong", err)
		}
	})
	t.Run("NUL in an argument", func(t *testing.T) {
		_, _, _, err := runDirect(context.Background(), path, []string{"display-message", "-p", "a\x00b"}, base, false)
		if !errors.Is(err, errDirectArgument) {
			t.Fatalf("direct: %v, want errDirectArgument", err)
		}
	})
	t.Run("no server", func(t *testing.T) {
		gone := socketPathFromEnv(tmuxtest.Socket(t, "dgone"))
		_, _, _, err := runDirect(context.Background(), gone, []string{"list-sessions"}, base, false)
		if !errors.Is(err, errDirectNoServer) {
			t.Fatalf("direct: %v, want errDirectNoServer", err)
		}
	})
	// The helpers turn a too-long or NUL-bearing read into a fork, which
	// says what tmux says about it.
	t.Run("too long through the helper", func(t *testing.T) {
		checkReadHelpers(t, d, d.args("display-message", "-p", strings.Repeat("x", 17000)))
	})
}

// withEnv is base with each key in kv replaced (KEY=VALUE) or removed (KEY).
func withEnv(base []string, kv ...string) []string {
	drop := map[string]bool{}
	var add []string
	for _, entry := range kv {
		key, _, set := strings.Cut(entry, "=")
		drop[key] = true
		if set {
			add = append(add, entry)
		}
	}
	out := make([]string, 0, len(base)+len(add))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !drop[key] {
			out = append(out, entry)
		}
	}
	return append(out, add...)
}

func forkRun(bin, socket string, env, argv []string) (stdout, stderr []byte, exit int) {
	cmd := exec.Command(bin, append([]string{utf8Client, "-L", socket}, argv...)...)
	cmd.Env = env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		exit = exitErr.ExitCode()
	case err != nil:
		exit = -1
	}
	return out.Bytes(), errOut.Bytes(), exit
}
