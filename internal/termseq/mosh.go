package termseq

import (
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// moshServer is the process every mosh session runs its shell under.
const moshServer = "mosh-server"

// maxAncestry bounds the walk up from a client, past any shells, sudo or
// nested tmux between it and the process that owns the terminal.
const maxAncestry = 32

var (
	// tmuxClients lists the clients attached to the session hosting this
	// pane, one "pid\tflags\tactivity\tpane" line each.
	tmuxClients = func() (string, error) {
		socket, session := tmuxTarget(os.Getenv("TMUX"))
		args := []string{"-S", socket, "list-clients", "-F", "#{client_pid}\t#{client_flags}\t#{client_activity}\t#{pane_id}"}
		if session != "" {
			args = append(args, "-t", session)
		}
		tmuxguard.Enforce(args)
		out, err := exec.Command("tmux", args...).Output()
		return string(out), err
	}
	boardPane = func() string { return os.Getenv("TMUX_PANE") }
	selfPID   = func() int32 { return int32(os.Getpid()) }
	// parentOf names a process and gives its parent's pid.
	parentOf = func(pid int32) (name string, ppid int32, err error) {
		proc, err := process.NewProcess(pid)
		if err != nil {
			return "", 0, err
		}
		if name, err = proc.Name(); err != nil {
			return "", 0, err
		}
		ppid, err = proc.Ppid()
		return name, ppid, err
	}
)

// tmuxTarget splits $TMUX ("<socket>,<server pid>,<session id>") into the
// socket and the session in -t form, "" when $TMUX names none.
func tmuxTarget(tmuxEnv string) (socket, session string) {
	fields := strings.Split(tmuxEnv, ",")
	if len(fields) > 2 && fields[2] != "" {
		session = "$" + fields[2]
	}
	return fields[0], session
}

// Mosh reports whether the terminal drawing this process reaches it through
// mosh, which forwards OSC 52 clipboard writes but drops OSC 8 hyperlinks,
// so a link drawn on the board is plain text there.
//
// Neither the environment nor tmux's session environment can say so: mosh
// sets no variable of its own, it keeps the SSH_CONNECTION of the ssh that
// launched it, and under tmux this process's environment and ancestry are
// the tmux server's, not the viewer's. What does say so is the client: a
// tmux client attached from a mosh session descends from mosh-server. So
// under tmux the walk starts at the client viewing this pane, and outside
// tmux at this process.
func Mosh() bool {
	pid := selfPID()
	if inTmux() {
		out, err := tmuxClients()
		if err != nil {
			return false
		}
		if pid = viewingClient(out, boardPane()); pid == 0 {
			return false
		}
	}
	return descendsFromMosh(pid)
}

// viewingClient picks, out of list-clients lines, the client most likely in
// front of the user: one showing pane over one that is not, then a focused
// one, then the one that moved last. Zero means no client answered.
func viewingClient(reply, pane string) int32 {
	type client struct {
		pid      int32
		onPane   bool
		focused  bool
		activity int64
	}
	var best client
	for _, line := range strings.Split(strings.TrimSpace(reply), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			continue
		}
		pid, err := strconv.ParseInt(fields[0], 10, 32)
		if err != nil || pid <= 0 {
			continue
		}
		activity, _ := strconv.ParseInt(fields[2], 10, 64)
		c := client{pid: int32(pid), onPane: pane != "" && fields[3] == pane, activity: activity}
		for _, flag := range strings.Split(fields[1], ",") {
			if flag == "focused" {
				c.focused = true
			}
		}
		better := best.pid == 0 ||
			c.onPane && !best.onPane ||
			c.onPane == best.onPane && c.focused && !best.focused ||
			c.onPane == best.onPane && c.focused == best.focused && c.activity > best.activity
		if better {
			best = c
		}
	}
	return best.pid
}

// descendsFromMosh walks up from pid looking for mosh-server.
func descendsFromMosh(pid int32) bool {
	for range maxAncestry {
		if pid <= 1 {
			return false
		}
		name, ppid, err := parentOf(pid)
		if err != nil {
			return false
		}
		if name == moshServer {
			return true
		}
		if ppid == pid {
			return false
		}
		pid = ppid
	}
	return false
}
