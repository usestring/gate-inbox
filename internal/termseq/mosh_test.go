package termseq

import (
	"errors"
	"testing"
)

// fakeProcs stands in for the process table: each pid's name and parent.
type fakeProc struct {
	name string
	ppid int32
}

func fakeTree(t *testing.T, procs map[int32]fakeProc) {
	t.Helper()
	orig := parentOf
	t.Cleanup(func() { parentOf = orig })
	parentOf = func(pid int32) (string, int32, error) {
		proc, ok := procs[pid]
		if !ok {
			return "", 0, errors.New("no such process")
		}
		return proc.name, proc.ppid, nil
	}
}

// fakeClients answers list-clients with reply, as tmux on the board's session.
func fakeClients(t *testing.T, tmux bool, reply, pane string, self int32) {
	t.Helper()
	origTmux, origClients, origPane, origSelf := inTmux, tmuxClients, boardPane, selfPID
	t.Cleanup(func() { inTmux, tmuxClients, boardPane, selfPID = origTmux, origClients, origPane, origSelf })
	inTmux = func() bool { return tmux }
	tmuxClients = func() (string, error) { return reply, nil }
	boardPane = func() string { return pane }
	selfPID = func() int32 { return self }
}

// The machine the board runs on, as ps would draw it: a mosh session and an
// ssh session each with a shell running `tmux attach`, the tmux server under
// init, and a board started straight from a mosh shell.
var host = map[int32]fakeProc{
	1:   {name: "systemd"},
	100: {name: "mosh-server", ppid: 1},
	101: {name: "zsh", ppid: 100},
	102: {name: "tmux: client", ppid: 101},
	200: {name: "sshd", ppid: 1},
	201: {name: "sshd-session", ppid: 200},
	202: {name: "bash", ppid: 201},
	203: {name: "tmux: client", ppid: 202},
	300: {name: "tmux: server", ppid: 1},
	301: {name: "gate-inbox", ppid: 300},
	400: {name: "gate-inbox", ppid: 101},
}

func TestMosh(t *testing.T) {
	cases := []struct {
		name  string
		tmux  bool
		reply string
		pane  string
		self  int32
		want  bool
	}{
		{name: "board run straight from a mosh shell", self: 400, want: true},
		{name: "board run straight from an ssh shell", self: 202, want: false},
		{name: "tmux viewed from mosh", tmux: true, self: 301,
			reply: "102\tattached,focused,UTF-8\t1700000000\t%1\n", pane: "%1", want: true},
		{name: "tmux viewed over ssh", tmux: true, self: 301,
			reply: "203\tattached,focused,UTF-8\t1700000000\t%1\n", pane: "%1", want: false},
		// The server's own ancestry never decides it: it is under init either way.
		{name: "tmux with no client attached", tmux: true, self: 301, reply: "", want: false},
		{name: "mosh client on another window, ssh client on the board", tmux: true, self: 301, pane: "%1",
			reply: "102\tattached,focused\t1700000900\t%7\n203\tattached\t1700000000\t%1\n", want: false},
		{name: "both on the board, the mosh one focused", tmux: true, self: 301, pane: "%1",
			reply: "203\tattached\t1700000900\t%1\n102\tattached,focused\t1700000000\t%1\n", want: true},
		{name: "both on the board, neither focused, mosh moved last", tmux: true, self: 301, pane: "%1",
			reply: "203\tattached\t1700000000\t%1\n102\tattached\t1700000900\t%1\n", want: true},
		{name: "a client that has since exited", tmux: true, self: 301, pane: "%1",
			reply: "999\tattached,focused\t1700000000\t%1\n", want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeTree(t, host)
			fakeClients(t, c.tmux, c.reply, c.pane, c.self)
			if got := Mosh(); got != c.want {
				t.Fatalf("Mosh() = %v, want %v", got, c.want)
			}
		})
	}
}

// A process table with a loop in it, which a read racing pid reuse can see,
// ends the walk instead of spinning.
func TestMoshStopsOnALoop(t *testing.T) {
	fakeTree(t, map[int32]fakeProc{10: {name: "a", ppid: 11}, 11: {name: "b", ppid: 10}})
	fakeClients(t, false, "", "", 10)
	if Mosh() {
		t.Fatal("Mosh() = true for a loop with no mosh-server in it")
	}
}

// A tmux that cannot be asked is no evidence of mosh.
func TestMoshWithoutAnAnswerFromTmux(t *testing.T) {
	fakeTree(t, host)
	fakeClients(t, true, "", "%1", 400)
	tmuxClients = func() (string, error) { return "", errors.New("no server running") }
	if Mosh() {
		t.Fatal("Mosh() = true with tmux unreachable")
	}
}

// A mosh user whose tmux session environment no longer carries
// SSH_CONNECTION (a local client attached after them, or an
// update-environment without it) is still on a remote terminal.
func TestRemoteUnderMoshWithoutSSHConnection(t *testing.T) {
	fakeSession(t, true, "", "-SSH_CONNECTION\n", nil)
	orig := mosh
	t.Cleanup(func() { mosh = orig })
	mosh = func() bool { return true }
	if !Remote() {
		t.Fatal("Remote() = false for a mosh client")
	}
	mosh = func() bool { return false }
	if Remote() {
		t.Fatal("Remote() = true for a local client")
	}
}

func TestTmuxTarget(t *testing.T) {
	socket, session := tmuxTarget("/tmp/tmux-1000/default,4242,3")
	if socket != "/tmp/tmux-1000/default" || session != "$3" {
		t.Fatalf("tmuxTarget = %q, %q", socket, session)
	}
	if _, session := tmuxTarget("/tmp/tmux-1000/default"); session != "" {
		t.Fatalf("session = %q for a TMUX without one", session)
	}
}
