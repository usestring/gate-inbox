package tmux

import (
	"strconv"
	"strings"
)

// A previewed window belongs to whichever device somebody typed or scrolled
// on last: the board, through its pin, or a client showing the window full
// screen. tmux's client_activity is the clock for both, since it moves on
// keys and mouse input, wheel notches included, and not on a terminal
// resizing. Two things move it that are not a person, and are read out:
//
//   - Attaching. A new client starts with its activity at its creation
//     time, and the terminal's replies to tmux's opening queries land a
//     moment later. Activity within attachSettle of creation is the
//     connection, not use, so a phone reconnecting or a laptop arriving
//     takes nothing from whoever was using the window.
//   - Focus reports, with focus-events on: a terminal window gaining or
//     losing focus moves activity like a key. The focused flag flipping
//     between two reads marks the move as one of those.
//
// tmux only says when a client last moved, so the manager keeps the last
// real use it saw per client.

// attachSettle is how long after a client connects its activity is still
// the connection's: the replies to tmux's queries arrive within
// milliseconds, and activity is counted in whole seconds.
const attachSettle = 2

// clientFormat is one client as the owner reads it.
const clientFormat = "#{client_control_mode}\t#{client_name}\t#{client_created}\t#{client_activity}\t#{client_flags}\t#{window_id}\t#{session_name}"

// windowUseFormat is the previewed window as SettlePin and Resize read it.
const windowUseFormat = "#{window_id}\t#{window_width}x#{window_height}\t#{" + previewSizeOption + "}"

type owner int

const (
	ownerBoard owner = iota
	ownerViewer
	ownerTie
)

// clientRow is one line of clientFormat.
type clientRow struct {
	name     string
	created  int64
	activity int64
	focused  bool
	window   string
	session  string
}

// clientUse is what the manager last saw of a client, and the last time it
// counted as used.
type clientUse struct {
	created  int64
	activity int64
	focused  bool
	used     int64
}

// windowUse is the previewed window and every client on its server.
type windowUse struct {
	window, size, pin string
	clients           []clientRow
}

func parseClients(out string) []clientRow {
	var rows []clientRow
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 7 || f[0] == "1" || f[1] == "" {
			continue
		}
		created, err1 := strconv.ParseInt(f[2], 10, 64)
		activity, err2 := strconv.ParseInt(f[3], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		rows = append(rows, clientRow{
			name: f[1], created: created, activity: activity,
			focused: strings.Contains(","+f[4]+",", ",focused,"),
			window:  f[5], session: f[6],
		})
	}
	return rows
}

// readWindowUse reads the window target sits in, its size and pin, and the
// clients on its server, in one call. A read that fails is not ok, which
// callers treat as the board's: what Resize did before it asked.
func (d *Driver) readWindowUse(id, target string) (windowUse, bool) {
	out, err := d.runAt(id, "display-message", "-p", "-t", target, windowUseFormat, ";",
		"list-clients", "-F", clientFormat)
	if err != nil {
		return windowUse{}, false
	}
	head, rest, _ := strings.Cut(strings.TrimRight(out, "\n"), "\n")
	f := strings.Split(head, "\t")
	if len(f) != 3 || f[0] == "" {
		return windowUse{}, false
	}
	return windowUse{window: f[0], size: f[1], pin: f[2], clients: parseClients(rest)}, true
}

// windowOwner decides who the window is sized for, and updates the use
// ledger from the clients it read.
func (d *Driver) windowOwner(target Target, st windowUse) owner {
	used := d.noteUses(target.Socket, st.clients)
	var viewer int64
	anyViewer := false
	for _, c := range st.clients {
		if c.window == st.window {
			anyViewer = true
			viewer = max(viewer, used[c.name])
		}
	}
	if !anyViewer || viewer == 0 {
		return ownerBoard
	}
	return compareUse(d.boardUse(), viewer)
}

// compareUse orders the board's last use against the viewers'. Activity is
// whole seconds, so the same second is a tie and moves nothing rather than
// flipping the window between two terminals.
func compareUse(board, viewer int64) owner {
	switch {
	case viewer == 0 || board > viewer:
		return ownerBoard
	case viewer > board:
		return ownerViewer
	}
	return ownerTie
}

// boardUse is the last use of any client showing the manager's own session,
// read from the manager's own server, which need not be the window's. Zero
// when the manager is not under tmux or its server will not answer: a board
// with no client anyone has used takes nothing from one that has.
func (d *Driver) boardUse() int64 {
	pane, socket := OwnPane()
	if pane == "" {
		return 0
	}
	out, err := d.output([]string{"-L", socket, "display-message", "-p", "-t", pane, "#{session_name}", ";",
		"list-clients", "-F", clientFormat})
	if err != nil {
		return 0
	}
	home, rest, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
	clients := parseClients(rest)
	used := d.noteUses(socket, clients)
	var last int64
	for _, c := range clients {
		if c.session == home {
			last = max(last, used[c.name])
		}
	}
	return last
}

// noteUses folds one full read of a server's clients into the ledger and
// returns each client's last real use. Clients gone from the read are
// dropped, so a reused tty name starts over.
func (d *Driver) noteUses(socket string, clients []clientRow) map[string]int64 {
	d.usesMu.Lock()
	defer d.usesMu.Unlock()
	if d.uses == nil {
		d.uses = map[string]map[string]clientUse{}
	}
	prev := d.uses[socket]
	next := make(map[string]clientUse, len(clients))
	used := make(map[string]int64, len(clients))
	for _, c := range clients {
		u := nextUse(prev[c.name], c)
		next[c.name] = u
		used[c.name] = u.used
	}
	d.uses[socket] = next
	return used
}

// nextUse is one client's ledger entry after a read. Activity that moved is
// use unless it is the connection settling or the focused flag flipped with
// it. A client seen for the first time counts its activity unless that is
// the connection's; whether a focus report moved it before the manager
// looked cannot be told.
func nextUse(prev clientUse, c clientRow) clientUse {
	fresh := prev.created != c.created
	u := clientUse{created: c.created, activity: c.activity, focused: c.focused, used: prev.used}
	if fresh {
		u.used = 0
	}
	if c.activity-c.created <= attachSettle {
		return u
	}
	if fresh || (c.activity != prev.activity && c.focused == prev.focused) {
		u.used = c.activity
	}
	return u
}
