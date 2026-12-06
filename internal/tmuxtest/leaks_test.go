package tmuxtest

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// startServer starts a server on its own socket, with one session running
// command, and does not arrange for it to be killed: that is the test's job,
// because the tests below are about what happens to a server nobody killed.
func startServer(t *testing.T, socket, session, command string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", session, command).CombinedOutput()
	if err != nil {
		t.Fatalf("starting a server on %s: %v\n%s", socket, err, out)
	}
}

func leakedOn(socket string, leaked []LeakedServer) (LeakedServer, bool) {
	for _, l := range leaked {
		if l.Socket == socket {
			return l, true
		}
	}
	return LeakedServer{}, false
}

func TestALeftRunningServerIsReportedWithItsSessions(t *testing.T) {
	socket := NewSocket("leakcheck")
	t.Cleanup(func() { KillServer(socket); ReapSocket(socket) })
	startServer(t, socket, "left-behind", "sleep 300")

	leak, ok := leakedOn(socket, LeakedServers(0))
	if !ok {
		t.Fatalf("a server still running on %s was not reported", socket)
	}
	if leak.PID <= 0 {
		t.Errorf("the leak names no server process: %+v", leak)
	}
	if len(leak.Sessions) != 1 || leak.Sessions[0] != "left-behind" {
		t.Errorf("the leak names sessions %v, want [left-behind]", leak.Sessions)
	}

	KillServer(socket)
	if _, still := leakedOn(socket, LeakedServers(5*time.Second)); still {
		t.Fatalf("%s was still reported after its server was killed", socket)
	}
}

// A server whose last session has just ended is on its way out, which is a
// test cleaning up and not one that did not: the check waits that out rather
// than report every test that ends its sessions instead of the server.
func TestAServerThatIsStillExitingIsNotALeak(t *testing.T) {
	socket := NewSocket("leakexit")
	t.Cleanup(func() { KillServer(socket); ReapSocket(socket) })
	startServer(t, socket, "ending", "sleep 2")

	// Right after the start the server is up, and the call below has to wait for
	// it to go. On a machine slow enough that it is gone already there is
	// nothing to wait for, and the assertion still holds: this does not skip,
	// because a skip in CI fails the job unless it is listed.
	if _, ok := leakedOn(socket, LeakedServers(0)); !ok {
		t.Log("the server was already gone: nothing was mid-exit to wait for")
	}
	if _, ok := leakedOn(socket, LeakedServers(15*time.Second)); ok {
		t.Fatalf("a server whose only session ended was reported as a leak")
	}
}

func TestAStaleSocketFileIsNotAServer(t *testing.T) {
	socket := NewSocket("leakstale")
	t.Cleanup(func() { KillServer(socket); ReapSocket(socket) })
	startServer(t, socket, "gone", "sleep 300")
	// kill-server leaves the socket file behind: tmux unlinks nothing on exit.
	KillServer(socket)

	if _, ok := leakedOn(socket, LeakedServers(0)); ok {
		t.Fatalf("a socket file with no server behind it was reported as a leak")
	}
}

func TestACleanRunKeepsItsExitCodeAndSaysNothing(t *testing.T) {
	var report bytes.Buffer
	for _, code := range []int{0, 1, 2} {
		report.Reset()
		if got := failOnLeaks(code, &report, 0); got != code {
			t.Errorf("failOnLeaks(%d) with no leak = %d, want the code unchanged", code, got)
		}
		if report.Len() != 0 {
			t.Errorf("a run with no leak reported %q", report.String())
		}
	}
}

func TestALeakFailsAPassingRunAndNamesWhereToLook(t *testing.T) {
	socket := NewSocket("leakfail")
	t.Cleanup(func() { KillServer(socket); ReapSocket(socket) })
	// A server's environment is its first client's, which is how a report can
	// say which process started it. Set before the server starts.
	t.Setenv("GATE_INBOX_LEAKCHECK_PROBE", "started-by-this-test")
	startServer(t, socket, "forgotten", "sleep 300")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	var report bytes.Buffer
	if got := failOnLeaks(0, &report, 0); got == 0 {
		t.Fatal("a run that left a server running passed")
	}
	// The age, the pane's command and directory, and the starter's environment
	// are what say which test started it: a report that names only a socket
	// sent a reader to the whole package.
	for _, want := range []string{
		socket, "forgotten", "tmuxtest.Socket", ", up ", "sleep 300", "The tests ran for",
		" in " + wd, "env GATE_INBOX_LEAKCHECK_PROBE=started-by-this-test",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("the leak report does not mention %q:\n%s", want, report.String())
		}
	}

	// A run that already failed keeps its own code: the leak is reported, not
	// allowed to turn a 2 into a 1 or hide behind one.
	report.Reset()
	if got := failOnLeaks(2, &report, 0); got != 2 {
		t.Errorf("failOnLeaks(2) with a leak = %d, want the failing code kept", got)
	}
	if !strings.Contains(report.String(), socket) {
		t.Errorf("a failing run did not report its leak:\n%s", report.String())
	}
}

// withoutThisRunsDirectory is the environment of a child that is not part of
// this run. The parent's private directory is what makes a child inherit it and
// leave the checking to the parent, so such a child gets neither variable.
func withoutThisRunsDirectory() []string {
	var env []string
	for _, kv := range Environ() {
		if strings.HasPrefix(kv, "TMUX_TMPDIR=") || strings.HasPrefix(kv, tmuxguard.PrivateDirEnv+"=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// leakHelperEnv selects what TestLeakHelperProcess does when this binary is
// run as the child of TestARunWiredToTheCheckFailsOnALeakedServer.
const leakHelperEnv = "GATE_INBOX_TMUXTEST_LEAK_HELPER"

// TestLeakHelperProcess is not a test: it is the body of a child test binary,
// which starts a server and either kills it or does not. Run on its own it
// does nothing.
func TestLeakHelperProcess(t *testing.T) {
	mode := os.Getenv(leakHelperEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "leaks":
		startServer(t, NewSocket("helper"), "left-in-the-child", "sleep 300")
	case "tidy":
		startServer(t, Socket(t, "helper"), "ended-in-the-child", "sleep 300")
	}
}

// The unit tests above prove the check; this one proves Run calls it. A child
// of this binary owns a private directory of its own, runs one test that
// starts a server, and exits through Run like every package's TestMain does.
func TestARunWiredToTheCheckFailsOnALeakedServer(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	env := withoutThisRunsDirectory()
	child := func(mode string) (string, int) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestLeakHelperProcess$")
		cmd.Env = append(env, leakHelperEnv+"="+mode)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return string(out), 0
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		}
		t.Fatalf("running the child binary: %v\n%s", err, out)
		return "", -1
	}

	out, code := child("leaks")
	if code == 0 {
		t.Errorf("a package whose test left a server running passed:\n%s", out)
	}
	for _, want := range []string{"the tests left 1 tmux server(s) running", "gitest-helper-", "left-in-the-child"} {
		if !strings.Contains(out, want) {
			t.Errorf("the child's report does not mention %q:\n%s", want, out)
		}
	}

	out, code = child("tidy")
	if code != 0 || strings.Contains(out, "tmux server(s) running") {
		t.Errorf("a package whose test killed its server failed (exit %d):\n%s", code, out)
	}
}
