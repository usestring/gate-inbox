package app

import (
	"os"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// A claude the board adopted has no GATE_INBOX_SESSION_ID, so its shell
// commands find their row through the pane's adoption marker; a launched
// session's environment still wins.
func TestCallerIDFallsBackToTheAdoptionMarker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(codexThreadEnv, "")
	t.Setenv(hooks.EnvSessionID, "")
	t.Setenv("TMUX", "/run/tmux-test/default,4242,0")
	t.Setenv("TMUX_PANE", "%7")
	if got := callerID(dir); got != "" {
		t.Fatalf("callerID with no marker = %q, want none", got)
	}
	if err := hooks.NewManager(dir).SyncAdopted([]hooks.AdoptedPane{
		{ID: "a1b2c3d4", ServerPID: 4242, PaneID: "%7", AgentPID: os.Getppid()},
	}); err != nil {
		t.Fatal(err)
	}
	if got := callerID(dir); got != "a1b2c3d4" {
		t.Fatalf("callerID in an adopted pane = %q, want a1b2c3d4", got)
	}
	t.Setenv(hooks.EnvSessionID, "launched")
	if got := callerID(dir); got != "launched" {
		t.Fatalf("callerID with a launch's id = %q, want launched", got)
	}
	t.Setenv(hooks.EnvSessionID, "")
	t.Setenv("TMUX_PANE", "")
	if got := callerID(dir); got != "" {
		t.Fatalf("callerID outside tmux = %q, want none", got)
	}
}

// A command codex's shell tool runs carries CODEX_THREAD_ID, and its
// GATE_INBOX_SESSION_ID, when it has one, is the daemon's: whichever pane
// started it. A thread the board holds names the row; any other thread
// falls through to the environment as before.
func TestCallerIDResolvesACodexThread(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv(hooks.EnvSessionID, "daemonrow")
	const thread = "0190a000-0000-7000-8000-00000000000a"
	t.Setenv(codexThreadEnv, thread)
	if got := callerID(dir); got != "daemonrow" {
		t.Fatalf("callerID for an unbound thread = %q, want the environment's daemonrow", got)
	}
	if err := hooks.NewManager(dir).SyncCodex([]hooks.CodexRow{
		{ID: "adoptedcx", Thread: thread, Adopted: true, Socket: "/run/gi-test.sock", Pane: "%3"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := callerID(dir); got != "adoptedcx" {
		t.Fatalf("callerID for a bound thread = %q, want adoptedcx", got)
	}
	t.Setenv(codexThreadEnv, "")
	if got := callerID(dir); got != "daemonrow" {
		t.Fatalf("callerID without a thread = %q, want daemonrow", got)
	}
}
