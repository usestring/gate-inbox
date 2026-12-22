package tmux

// What the four helpers in logexec.go hand a caller for a read: the bytes,
// the error and its text, the stderr reachable through stderrOf. Each case is
// measured against tmux run by hand on the same server with the driver's own
// binary and environment, so these pin exactly what a forked tmux returns,
// and any other transport under the helpers has to return the same.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

type readCase struct {
	name string
	argv []string
}

// readCases are the reads the board makes, in the formats it makes them,
// plus the failures a reader has to tell apart: a missing session, a bad
// target, an error partway through a command list.
func readCases(panes []string, session string) []readCase {
	return []readCase{
		{"display pane_current_path", []string{"display-message", "-p", "-t", panes[0], "#{pane_current_path}"}},
		{"list-panes scan format", []string{"list-panes", "-a", "-F", "\x1fmark#{session_name} #{pane_pid} #{pane_current_path}"}},
		{"list-panes server format", []string{"list-panes", "-a", "-F", "#{pane_id} #{pane_pid} #{window_activity} #{pane_current_command} #{session_name}"}},
		{"list-windows", []string{"list-windows", "-a", "-F", "#{session_name} #{window_index} #{window_name}"}},
		{"list-sessions", []string{"list-sessions", "-F", "#{session_name} #{session_windows}"}},
		{"list-clients", []string{"list-clients", "-F", "#{client_name}"}},
		{"has-session present", []string{"has-session", "-t", "=" + session}},
		{"has-session missing", []string{"has-session", "-t", "=gi_missing"}},
		{"bad pane target", []string{"display-message", "-p", "-t", "%9999", "#{pane_id}"}},
		{"error mid list", []string{"display-message", "-p", "a", ";", "display-message", "-t", "%9999", "-p", "b", ";", "display-message", "-p", "c"}},
		{"show-options", []string{"show-options", "-g", "-v", "history-limit"}},
		{"show-options unknown", []string{"show-options", "-g", "-v", "no-such-option"}},
		{"show-environment", []string{"show-environment", "-t", session}},
		{"untargeted display", []string{"display-message", "-p", "#{session_name} #{pane_id}"}},
		{"control chars in format", []string{"display-message", "-p", "-t", panes[0], "a\x01b\tc\x7fd é"}},
		{"unknown command", []string{"no-such-command"}},
	}
}

// tmuxRef is what a forked tmux prints: stdout and stderr apart, the two as
// one pipe receives them, and the exit status.
type tmuxRef struct {
	stdout, stderr, combined []byte
	exit                     int
}

func runRef(t *testing.T, d *Driver, full []string) tmuxRef {
	t.Helper()
	env := withoutBoardSecrets(tmuxtest.Environ())
	// ScrubEnv drops TMUX and TMUX_PANE, but the "in a pane" case sets them
	// to this test's own server and the direct client reads them (TMUX makes
	// the client UTF-8), so the fork it is held to must see them too.
	if inPane, ok := os.LookupEnv("TMUX"); ok {
		socket, _, _ := strings.Cut(inPane, ",")
		tmuxtest.CheckArgs(t, "-S", socket)
		env = append(env, "TMUX="+inPane, "TMUX_PANE="+os.Getenv("TMUX_PANE"))
	}
	split := exec.Command(d.bin, full...)
	split.Env = env
	var out, errOut bytes.Buffer
	split.Stdout, split.Stderr = &out, &errOut
	ref := tmuxRef{exit: exitCode(t, split.Run())}
	ref.stdout, ref.stderr = out.Bytes(), errOut.Bytes()
	both := exec.Command(d.bin, full...)
	both.Env = env
	combined, err := both.CombinedOutput()
	if code := exitCode(t, err); code != ref.exit {
		t.Fatalf("tmux %q exited %d, then %d", full, ref.exit, code)
	}
	ref.combined = combined
	return ref
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	t.Fatalf("tmux did not run: %v", err)
	return -1
}

// sameExit checks that a helper's error says what the fork's exit status
// said, in exec's words, with the code reachable the way exec's is.
func sameExit(t *testing.T, helper string, err error, exit int) {
	t.Helper()
	if exit == 0 {
		if err != nil {
			t.Errorf("%s: %v, want nil (tmux exited 0)", helper, err)
		}
		return
	}
	if err == nil {
		t.Errorf("%s: nil error, want exit status %d", helper, exit)
		return
	}
	if want := fmt.Sprintf("exit status %d", exit); err.Error() != want {
		t.Errorf("%s: error %q, want %q", helper, err, want)
	}
	var coded interface{ ExitCode() int }
	if !errors.As(err, &coded) || coded.ExitCode() != exit {
		t.Errorf("%s: error %v carries no exit code %d", helper, err, exit)
	}
}

// checkReadHelpers runs full through every helper and compares each with
// what tmux printed for it.
func checkReadHelpers(t *testing.T, d *Driver, full []string) {
	t.Helper()
	ref := runRef(t, d, full)

	out, err := d.output(full)
	if !bytes.Equal(out, ref.stdout) {
		t.Errorf("output: stdout\n got: %q\nwant: %q", out, ref.stdout)
	}
	sameExit(t, "output", err, ref.exit)
	if ref.exit != 0 && !bytes.Equal(stderrOf(err), ref.stderr) {
		t.Errorf("output: stderrOf\n got: %q\nwant: %q", stderrOf(err), ref.stderr)
	}

	out, err = d.combined(full)
	if !bytes.Equal(out, ref.combined) {
		t.Errorf("combined: output\n got: %q\nwant: %q", out, ref.combined)
	}
	sameExit(t, "combined", err, ref.exit)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err = d.combinedWithin(ctx, full)
	if !bytes.Equal(out, ref.combined) {
		t.Errorf("combinedWithin: output\n got: %q\nwant: %q", out, ref.combined)
	}
	sameExit(t, "combinedWithin", err, ref.exit)

	sameExit(t, "silent", d.silent(full), ref.exit)
}

// readServer starts a private server with n sessions started in cwd and
// returns its driver, socket and pane ids, once the panes have stopped
// changing: a shell still starting would answer the fork and the helper
// differently and fail a comparison that has nothing to do with either.
func readServer(t *testing.T, name string, n int, cwd string) (*Driver, string, []string) {
	t.Helper()
	socket := tmuxtest.Socket(t, name)
	d, err := NewWithSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.CloseCaptureClients)
	for i := 0; i < n; i++ {
		if err := d.Create(fmt.Sprintf("%s%02d", name, i), cwd, "", nil, 200, 50); err != nil {
			t.Fatal(err)
		}
	}
	out, err := tmuxOn(socket, "list-panes", "-a", "-F", "#{session_name} #{pane_id}").Output()
	if err != nil {
		t.Fatal(err)
	}
	var panes []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] != anchorSession {
			panes = append(panes, fields[1])
		}
	}
	if len(panes) != n {
		t.Fatalf("want %d panes, have %d: %q", n, len(panes), out)
	}
	// A window's name trails its pane: tmux renames a window at most every
	// 500ms, and on Linux the first name can be read before the shell's exec,
	// as "tmux". So the name is watched too, for longer than that interval.
	var last string
	steady := 0
	for deadline := time.Now().Add(10 * time.Second); steady < 6 && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		now, _ := tmuxOn(socket, "list-panes", "-a", "-F", "#{pane_id} #{pane_current_command} #{window_activity} #{window_name}").Output()
		if string(now) == last {
			steady++
		} else {
			last, steady = string(now), 0
		}
	}
	return d, socket, panes
}

// shapeEnv is an environment the read helpers are compared under.
type shapeEnv struct {
	name string
	set  []string
}

// shapeEnvs are the environments a read is compared under. The locale
// decides whether tmux may send the client UTF-8, so it changes the bytes
// display, list and capture print. Inside a pane TMUX makes the client UTF-8
// whatever the locale, and TMUX_PANE, here pane, is what an untargeted
// command resolves against.
func shapeEnvs(socketPath, pane string) []shapeEnv {
	return []shapeEnv{
		{"utf8", []string{"LC_ALL=", "LC_CTYPE=", "LANG=C.UTF-8"}},
		{"C", []string{"LC_ALL=", "LC_CTYPE=", "LANG=C"}},
		{"in a pane", []string{"LC_ALL=", "LC_CTYPE=", "LANG=C", "TMUX=" + socketPath + ",1,0", "TMUX_PANE=" + pane}},
	}
}

func TestReadHelpersReturnWhatTmuxPrints(t *testing.T) {
	requireTmux(t)
	// A directory name the display and list output must carry unchanged: a
	// space, two- and three-byte UTF-8.
	dir := filepath.Join(t.TempDir(), "dir é✓ 漢")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	d, socket, panes := readServer(t, "dshape", 2, dir)
	path := socketPathFromEnv(socket)
	before := serverPID(t, d, socket)

	for _, env := range shapeEnvs(path, panes[1]) {
		for _, tc := range readCases(panes, "gi_dshape00") {
			t.Run(env.name+"/"+tc.name, func(t *testing.T) {
				for _, kv := range env.set {
					key, value, _ := strings.Cut(kv, "=")
					t.Setenv(key, value)
				}
				checkReadHelpers(t, d, d.args(tc.argv...))
			})
		}
	}
	if !strings.Contains(string(mustOutput(t, d, "display-message", "-p", "-t", panes[0], "#{pane_current_path}")), "dir é✓ 漢") {
		t.Fatal("pane_current_path lost the directory's name")
	}
	if after := serverPID(t, d, socket); after != before {
		t.Fatalf("server pid %d -> %d: the server restarted under the reads", before, after)
	}
}

func mustOutput(t *testing.T, d *Driver, argv ...string) []byte {
	t.Helper()
	out, err := d.output(d.args(argv...))
	if err != nil {
		t.Fatalf("%q: %v", argv, err)
	}
	return out
}

// A socket nobody listens on answers every read with tmux's own complaint,
// which noServer reads as "nothing of mine is here"; the text has to stay
// tmux's.
func TestReadHelpersOnASocketWithNoServer(t *testing.T) {
	requireTmux(t)
	d, err := NewWithSocket(tmuxtest.Socket(t, "dnone"))
	if err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{
		{"list-sessions"},
		{"has-session", "-t", "=gi_x"},
		{"list-panes", "-a", "-F", "#{pane_id}"},
	} {
		t.Run(argv[0], func(t *testing.T) {
			checkReadHelpers(t, d, d.args(argv...))
			out, _ := d.combined(d.args(argv...))
			if !noServer(string(out)) {
				t.Fatalf("%q on no server said %q, which noServer does not recognise", argv, out)
			}
		})
	}
}

// A server that has stopped answering ends a combinedWithin call at its
// deadline as ErrTimeout over no output, whether or not this process has
// spoken to that server before.
func TestAReadOnAStoppedServerEndsAtItsDeadline(t *testing.T) {
	requireTmux(t)
	d, socket, _ := readServer(t, "dstop", 1, t.TempDir())
	pid := serverPID(t, d, socket)
	stopped := false
	t.Cleanup(func() {
		if stopped {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
	})
	full := d.args("list-panes", "-a", "-F", "#{pane_id}")
	for _, round := range []string{"first call", "after a call that answered"} {
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		stopped = true
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		out, err := d.combinedWithin(ctx, full)
		took := time.Since(start)
		cancel()
		if !errors.Is(err, ErrTimeout) || out != nil {
			t.Fatalf("%s: got %q, %v; want ErrTimeout over no output", round, out, err)
		}
		if took > 2*time.Second {
			t.Fatalf("%s: a 300ms deadline took %s", round, took)
		}
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		stopped = false
		if _, err := d.combined(full); err != nil {
			t.Fatalf("%s: the server did not answer once resumed: %v", round, err)
		}
	}
}
