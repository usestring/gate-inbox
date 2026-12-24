package tmux

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// Only input counts as use. Connecting, the terminal's replies as it does,
// and a focus report moving activity like a key do not.
func TestNextUseCountsOnlyInput(t *testing.T) {
	const at = 1_800_000_000
	row := func(activity int64, focused bool) clientRow {
		return clientRow{name: "/dev/pts/1", created: at, activity: activity, focused: focused}
	}
	seen := func(activity int64, focused bool, used int64) clientUse {
		return clientUse{created: at, activity: activity, focused: focused, used: used}
	}
	cases := []struct {
		name string
		prev clientUse
		now  clientRow
		want int64
	}{
		{"just attached", clientUse{}, row(at, true), 0},
		{"its terminal's replies a second later", seen(at, true, 0), row(at+1, true), 0},
		{"first seen, typed long ago", clientUse{}, row(at+600, true), at + 600},
		{"typed", seen(at+600, true, at+600), row(at+700, true), at + 700},
		{"focus lost, nothing typed", seen(at+700, true, at+700), row(at+800, false), at + 700},
		{"focus back, nothing typed", seen(at+800, false, at+700), row(at+900, true), at + 700},
		{"nothing moved", seen(at+700, true, at+700), row(at+700, true), at + 700},
		{"a new client on a reused tty", clientUse{created: at - 50, activity: at - 10, used: at - 10}, row(at, true), 0},
	}
	for _, tc := range cases {
		if got := nextUse(tc.prev, tc.now).used; got != tc.want {
			t.Errorf("%s: used %d, want %d", tc.name, got, tc.want)
		}
	}
}

// The window goes to the device used last, and the same second moves it
// nowhere.
func TestCompareUseFollowsTheLastInput(t *testing.T) {
	cases := []struct {
		name          string
		board, viewer int64
		want          owner
	}{
		{"nobody in the window has typed", 100, 0, ownerBoard},
		{"the board after the viewer", 101, 100, ownerBoard},
		{"the viewer after the board", 100, 101, ownerViewer},
		{"nobody ever typed on the board", 0, 100, ownerViewer},
		{"the same second", 100, 100, ownerTie},
	}
	for _, tc := range cases {
		if got := compareUse(tc.board, tc.viewer); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A window previewed on the board and shown full screen on a desktop is
// sized for whichever was used last: the desktop typing takes it back from
// the pin without re-attaching, the board being used pins it again, and a
// terminal that only connects changes nothing.
func TestPreviewWindowFollowsTheDeviceUsedLast(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out attach settling, several seconds")
	}
	driver := requireTmux(t)
	id := uniqueID("lastused")
	if err := driver.Create(id, "/tmp", "exec cat", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	board := "board-" + id
	if out, err := tmuxOn(driver.socket, "new-session", "-d", "-s", board, "exec cat").CombinedOutput(); err != nil {
		t.Fatalf("board session: %v: %s", err, out)
	}
	t.Cleanup(func() { tmuxOn(driver.socket, "kill-session", "-t", "="+board).Run() })
	pane, err := tmuxOn(driver.socket, "display-message", "-p", "-t", "="+board+":", "#{pane_id}").Output()
	if err != nil {
		t.Fatalf("board pane: %v", err)
	}
	t.Setenv("TMUX", tmuxtest.SocketPath(driver.socket)+","+strconv.Itoa(os.Getpid())+",0")
	t.Setenv("TMUX_PANE", strings.TrimSpace(string(pane)))

	size := func() string {
		t.Helper()
		out, err := driver.PaneState(id, "#{window_width}x#{window_height}")
		if err != nil {
			t.Fatalf("size: %v", err)
		}
		return strings.TrimSpace(out)
	}
	waitSize := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for size() != want {
			if time.Now().After(deadline) {
				t.Fatalf("window %s, want %s", size(), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if err := driver.Resize(id, 60, 20); err != nil || size() != "60x20" {
		t.Fatalf("Resize with nobody attached: %v, window %s", err, size())
	}

	terminals := tmuxtest.Socket(t, "lastused")
	t.Cleanup(func() { tmuxOn(terminals, "kill-server").Run() })
	attach := func(name, session string, w, h int) {
		t.Helper()
		if out, err := tmuxOn(terminals, "new-session", "-d", "-s", name, "-x", strconv.Itoa(w), "-y", strconv.Itoa(h),
			"tmux -L "+driver.socket+" attach-session -t ="+session).CombinedOutput(); err != nil {
			t.Fatalf("%s terminal: %v: %s", name, err, out)
		}
	}
	// A key the cat behind each terminal shrugs off, a second after the last
	// one so each use is its own second on tmux's clock.
	typeOn := func(name string) {
		t.Helper()
		time.Sleep(1100 * time.Millisecond)
		if out, err := tmuxOn(terminals, "send-keys", "-t", "="+name+":", "-l", "x").CombinedOutput(); err != nil {
			t.Fatalf("type on %s: %v: %s", name, err, out)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// A desktop attached straight to the session, pinned under it (its
	// status line takes a row once it has the window), and a phone on the
	// board.
	attach("desk", sessionName(id), 120, 40)
	attach("phone", board, 54, 46)
	time.Sleep((attachSettle + 1) * time.Second)
	if driver.SettlePin(id) || size() != "60x20" {
		t.Fatalf("connecting moved the window: %s", size())
	}

	typeOn("desk")
	if driver.SettlePin(id) {
		t.Fatal("the desktop typing reads as the board's pin to take")
	}
	waitSize("120x39")
	if err := driver.Resize(id, 70, 20); err != nil || size() != "120x39" {
		t.Fatalf("Resize under the desktop that typed last: %v, window %s", err, size())
	}

	typeOn("phone")
	if !driver.SettlePin(id) {
		t.Fatal("the phone using the board after the desktop does not read as a pin to take")
	}
	if err := driver.Resize(id, 70, 20); err != nil || size() != "70x20" {
		t.Fatalf("Resize once the board was used last: %v, window %s", err, size())
	}

	// A laptop arriving on the board is not use.
	attach("laptop", board, 216, 64)
	time.Sleep(time.Second)
	if driver.SettlePin(id) || size() != "70x20" {
		t.Fatalf("a laptop connecting moved the window: %s", size())
	}

	typeOn("desk")
	driver.SettlePin(id)
	waitSize("120x39")
}
