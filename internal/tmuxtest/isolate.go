package tmuxtest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// Isolation is a property of the test binary, not a habit: importing this
// package isolates the process before any TestMain or test runs.
//
// A test process inherits TMUX from the pane `go test` was typed into, and
// tmux honours TMUX ahead of TMUX_TMPDIR. A bare `tmux kill-server` in a
// test cleanup would take down the caller's live server, other tests would
// create and kill sessions there, and a real board would run against it
// through children that inherit the environment. So before anything else
// runs:
//
//   - TMUX and TMUX_PANE are unset, so nothing can follow them to a live pane;
//   - the GATE_INBOX_* variables a managed session runs with are unset. Run
//     from inside a board's session, a test inherited that session's exit and
//     status files: a fake agent's launch script exiting 0 wrote the live
//     board's record, and the board reported the session that ran the tests
//     as exited while it was still working;
//   - the provider wiring and Claude credentials an operator's shell may
//     carry are unset. Run from a session on a provider, a test inherited
//     GATE_INBOX_PROVIDER, so every launch it composed withheld that
//     session's wiring as a parent's, and the launch tests failed on values
//     they never set;
//   - TMUX_TMPDIR is a fresh directory of this run's own, so every -L socket
//     and every bare tmux resolves inside it and nowhere else;
//   - the tmux found first on PATH is a shim that starts every server with
//     -f /dev/null, so no test server loads the operator's config: see
//     shimTmux.
//
// A child test binary this one re-executes inherits the same directory rather
// than making another; PrivateDirEnv is how it tells the two apart.
func init() {
	isolate()
}

var (
	privateDir string
	// ownsPrivateDir is false in a child that inherited its parent's
	// directory: the parent tears it down, once.
	ownsPrivateDir bool
)

// sessionEnv is the environment that ties a process to a live board session.
var sessionEnv = []string{envname.SessionID, envname.Executable, envname.StatusFile, envname.ExitFile, envname.AgentPID}

// providerEnv are the variables a provider's wiring sets in a session, and the
// Claude credentials it withholds, that are not covered by providerEnvPrefixes.
// The providers package checks its wiring sets nothing outside these.
var providerEnv = []string{
	"GATE_INBOX_PROVIDER", "GATE_INBOX_PROVIDER_KEY", "GATE_INBOX_PI_PROVIDER",
	"ENABLE_PROMPT_CACHING_1H", "OPENCODE_CONFIG_CONTENT", "CLAUDE_CODE_OAUTH_TOKEN",
}

// providerEnvPrefixes cover the rest of the wiring: every ANTHROPIC_ variable
// (endpoint, credentials, model tiers, headers) and a provider's headers.
var providerEnvPrefixes = []string{"ANTHROPIC_", "GATE_INBOX_PROVIDER_HEADER_"}

// IsProviderEnv says key is part of a provider's wiring, which isolation
// unsets; see providerEnv.
func IsProviderEnv(key string) bool {
	if slices.Contains(providerEnv, key) {
		return true
	}
	for _, prefix := range providerEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func isolate() {
	os.Unsetenv("TMUX")
	os.Unsetenv("TMUX_PANE")
	for _, name := range sessionEnv {
		os.Unsetenv(name)
	}
	for _, kv := range os.Environ() {
		if key, _, _ := strings.Cut(kv, "="); IsProviderEnv(key) {
			os.Unsetenv(key)
		}
	}
	// A harness that drives git from outside the checkout points its
	// children at the repository with GIT_DIR rather than the working
	// directory. A fixture building a repository in a temp dir then builds
	// it in the harness's repository instead -- its remote add fails on
	// the origin that is already there, and every read answers from the
	// wrong repository. The suite never wants the ambient checkout: each
	// fixture brings a repository of its own.
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_WORK_TREE")
	if privateDir != "" {
		os.Setenv("TMUX_TMPDIR", privateDir)
		prependShimDir()
		return
	}
	if dir := os.Getenv(tmuxguard.PrivateDirEnv); dir != "" && os.Getenv("TMUX_TMPDIR") == dir {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			privateDir = dir
			prependShimDir()
			return
		}
	}
	dir, err := os.MkdirTemp(tempRoot(), "gitmux-")
	if err != nil {
		panic("tmuxtest: cannot create a private TMUX_TMPDIR: " + err.Error())
	}
	privateDir, ownsPrivateDir = dir, true
	os.Setenv("TMUX_TMPDIR", dir)
	os.Setenv(tmuxguard.PrivateDirEnv, dir)
	writeOwner(dir)
	shimTmux(dir)
}

// ownerFile is locked for as long as the test process that created a private
// directory is alive. ReapStrays tries the lock to tell a directory whose run
// died -- a -timeout panic or a SIGKILL skips every cleanup and TestMain's
// teardown -- from one a live run still owns. A lock rather than a pid because
// the kernel drops it when the process dies, and because a pid read from
// another pid namespace (a sandboxed run) names the wrong process.
const ownerFile = "owner.lock"

// owner holds the lock; it is never closed, so the lock lasts the process.
var owner *os.File

// writeOwner locks the file before it takes its name, so no reaper can open
// it unlocked. Go opens with O_CLOEXEC, so no child inherits the lock.
func writeOwner(dir string) {
	f, err := os.CreateTemp(dir, "owner-")
	if err != nil {
		return
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return
	}
	if os.Rename(f.Name(), filepath.Join(dir, ownerFile)) != nil {
		f.Close()
		return
	}
	owner = f
}

// shimDir is where the tmux shim lives inside a private directory.
func shimDir(dir string) string {
	return filepath.Join(dir, "bin")
}

// shimTmux puts a tmux ahead of the real one on PATH that adds -f /dev/null.
//
// Without it every test server loads ~/.tmux.conf, and an operator's config
// can run anything: tmux-continuum, tmux-resurrect and their kin fork a steady
// stream of run-shell jobs per server. Measured on the development host, those
// plugins alone added about 350 processes a second while tests ran.
//
// A shim rather than an argument at each call site because tests reach tmux
// three ways -- raw exec.Command("tmux", ...), the product driver, which
// resolves tmux with exec.LookPath, and child binaries that inherit this
// environment -- and only PATH reaches all three. The product's own argv is
// untouched: outside a test binary nothing puts the shim on PATH.
//
// -f only matters to the command that starts a server; a client of a running
// one ignores it, so adding it to every command is harmless.
func shimTmux(dir string) {
	real, err := exec.LookPath("tmux")
	if err != nil {
		// No tmux: the tests that need it skip.
		return
	}
	bin := shimDir(dir)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		panic("tmuxtest: cannot create the tmux shim directory: " + err.Error())
	}
	quoted := "'" + strings.ReplaceAll(real, "'", `'\''`) + "'"
	script := "#!/bin/sh\nexec " + quoted + " -f /dev/null \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o700); err != nil {
		panic("tmuxtest: cannot write the tmux shim: " + err.Error())
	}
	prependShimDir()
}

// ShimPath is the tmux shim on this run's PATH, or "" when tmux is not
// installed.
func ShimPath() string {
	path := filepath.Join(shimDir(privateDir), "tmux")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

// prependShimDir puts the shim first on PATH, once. A child that inherited its
// parent's environment already has it there.
func prependShimDir() {
	bin := shimDir(privateDir)
	if _, err := os.Stat(filepath.Join(bin, "tmux")); err != nil {
		return
	}
	path := os.Getenv("PATH")
	if first, _, _ := strings.Cut(path, string(os.PathListSeparator)); first == bin {
		return
	}
	os.Setenv("PATH", bin+string(os.PathListSeparator)+path)
}

// tempRoot is where the private directory goes. A unix socket path is capped
// near 104 bytes, and a deep TMPDIR plus tmux-<uid>/gitest-<family>-<suffix>
// can run past it, so a long one falls back to /tmp.
func tempRoot() string {
	if root := os.TempDir(); len(root) <= 40 {
		return root
	}
	return "/tmp"
}

// PrivateDir is this run's TMUX_TMPDIR.
func PrivateDir() string {
	return privateDir
}

// SocketPath is where tmux puts the server a -L socket name starts: inside
// PrivateDir. Tests that fake the TMUX a pane would carry build it from here,
// never from a literal /tmp/tmux-<uid>.
func SocketPath(socket string) string {
	return filepath.Join(tmuxguard.SocketDir(), socket)
}

// ScrubEnv is env made safe to hand a child process: TMUX and TMUX_PANE
// dropped, TMUX_TMPDIR forced to this run's private directory, and the git
// discovery variables dropped so a child's git call cannot be redirected
// into another repository. Every test that builds a child's environment
// from os.Environ() passes it through here;
// TestNoUnscrubbedEnviron enforces that.
func ScrubEnv(env []string) []string {
	kept := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "TMUX", "TMUX_PANE", "TMUX_TMPDIR", tmuxguard.PrivateDirEnv:
			continue
		case "GIT_DIR", "GIT_WORK_TREE":
			continue
		}
		if slices.Contains(sessionEnv, key) {
			continue
		}
		kept = append(kept, kv)
	}
	return append(kept, "TMUX_TMPDIR="+privateDir, tmuxguard.PrivateDirEnv+"="+privateDir)
}

// Environ is ScrubEnv(os.Environ()).
func Environ() []string {
	return ScrubEnv(os.Environ())
}

// Check fails the test if a tmux command on socket would reach a live server:
// the socket resolves into a live socket directory, or TMUX points at one.
func Check(t testing.TB, socket string) {
	t.Helper()
	CheckArgs(t, "-L", socket)
}

// CheckArgs is Check for a whole tmux argv (the arguments after the binary).
func CheckArgs(t testing.TB, args ...string) {
	t.Helper()
	if err := tmuxguard.Check(args); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tmuxguard.Resolve(args), privateDir+string(filepath.Separator)) {
		t.Fatalf("tmuxtest: tmux %s resolves to %s, outside this run's private TMUX_TMPDIR %s",
			strings.Join(args, " "), tmuxguard.Resolve(args), privateDir)
	}
}

// Main is the TestMain of a package whose tests can reach tmux, directly or
// through a child process: isolated before, torn down after.
func Main(m *testing.M) {
	os.Exit(Run(m.Run))
}

// Run wraps a test run in isolation: strays from earlier runs swept first, and
// afterwards every server this run started in its private directory killed,
// the clients that outlived them collected, and the directory removed.
//
// The sweep is also what would hide a test that never killed its server, so
// before it runs a server still answering fails the run: see failOnLeaks. A
// child test binary that inherited its parent's directory does not check, as
// the servers there are the parent's to account for.
func Run(run func() int) int {
	if startedAsTheManager() {
		return 0
	}
	isolate()
	ReapStrays()
	defer teardown()
	code := run()
	if ownsPrivateDir {
		code = failOnLeaks(code, os.Stderr, leakGrace)
	}
	return code
}

// startedAsTheManager reports whether this test binary was run the way the
// installed manager is: with a verb, not with the flags go test gives it.
//
// It happens because a test's pane or its stop command is told to run
// $GATE_INBOX_BIN or the running executable, and in a test that is the test
// binary. The binary has no verbs, so it ran its whole suite instead, with
// a server of its own for every package-level fixture and a harness for every
// test, until the pane that ran it was killed with the test that made it. Its
// cleanup never ran, which left servers behind that no test had started and
// none could end, and burned a suite's worth of CPU beside the tests that
// were being timed. Nothing can depend on that run: the verb it was asked for
// never happens. A package that wants a verb handles it before it calls Run.
func startedAsTheManager() bool {
	if len(os.Args) < 2 {
		return false
	}
	first := strings.TrimLeft(os.Args[1], "-")
	return !strings.HasPrefix(first, "test.") && first != "h" && first != "help"
}

// teardown ends everything in the private directory. It addresses each server
// by -S and the full path, never by name or by environment: the directory is
// this run's own, so nothing in it can be anybody else's.
func teardown() {
	if !ownsPrivateDir {
		return
	}
	dir := filepath.Join(privateDir, fmt.Sprintf("tmux-%d", os.Getuid()))
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			_ = exec.Command("tmux", "-S", filepath.Join(dir, entry.Name()), "kill-server").Run()
		}
	}
	for _, c := range Clients() {
		if path, ok := clientSocketPath(c); ok && strings.HasPrefix(path, privateDir+string(filepath.Separator)) {
			_ = syscall.Kill(c.PID, syscall.SIGKILL)
		}
	}
	_ = os.RemoveAll(privateDir)
}
