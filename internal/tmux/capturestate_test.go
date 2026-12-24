package tmux

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// The poll pass reads three things about a pane it is about to type into --
// the screen, the caret and whether a person has typed there lately -- and
// it used to fork a tmux for each of the last two, per session, every pass.
// They ride the capture's own command list now, so what has to hold is that
// the batch answers exactly what those two commands answer.
func TestCapturedStateMatchesTheCommandsItReplaces(t *testing.T) {
	driver := requireTmux(t)
	id := uniqueID("carets")
	const prompt = "state-marker> "
	if err := driver.Create(id, "/tmp", "printf '"+prompt+"'; exec cat", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	waitForPane(t, driver.socket, sessionName(id), strings.TrimSpace(prompt))

	capture, listed := driver.CapturePanes([]string{id})[id]
	if !listed || capture.Err != nil {
		t.Fatalf("capture: listed=%v err=%v", listed, capture.Err)
	}
	if !capture.State.Read {
		t.Fatalf("the chain brought back no state for %s: %q", id, capture.Text)
	}
	// The caret sits after the prompt the tool drew, which is the shape the
	// draft check reads: a caret at the end of a marker row and nothing
	// written past it is an empty composer.
	if capture.State.CursorX != len(prompt) || capture.State.CursorY != 0 {
		t.Errorf("caret at %d,%d, want %d,0 -- one column past %q",
			capture.State.CursorX, capture.State.CursorY, len(prompt), prompt)
	}
	x, y, err := driver.Cursor(id)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if x != capture.State.CursorX || y != capture.State.CursorY {
		t.Errorf("the chain read the caret at %d,%d where display-message reads %d,%d",
			capture.State.CursorX, capture.State.CursorY, x, y)
	}
	if capture.State.Width != 80 {
		t.Errorf("the chain read the pane %d wide, created 80", capture.State.Width)
	}
	at, err := driver.SessionInputAt(id)
	if err != nil {
		t.Fatalf("SessionInputAt: %v", err)
	}
	if !capture.State.InputAt.Equal(at) {
		t.Errorf("the chain read the last keystroke at %v where SessionInputAt reads %v", capture.State.InputAt, at)
	}
	// And specifically the zero time here, since a session no client has
	// attached to must not report its own creation as somebody typing --
	// that would hold every message to a fresh session for three seconds.
	if !at.IsZero() {
		t.Errorf("a session nobody has typed into reports a keystroke at %v", at)
	}
}

// The scrollback sweep asks for no state, so its blocks must come back the
// way they always did: text only, and the separator still the thing that
// ends them.
func TestAChainWithoutStateReadsTheSameText(t *testing.T) {
	driver := requireTmux(t)
	socket, panes := chainServer(t, 3)
	ids := adoptAll(t, driver, socket, panes)

	withState, states, err := driver.chainCapture(socket, targetsOf(driver, ids), true, "-e")
	if err != nil {
		t.Fatalf("chained capture with state: %v", err)
	}
	plain, none, err := driver.chainCapture(socket, targetsOf(driver, ids), false, "-e")
	if err != nil {
		t.Fatalf("chained capture without state: %v", err)
	}
	for i := range ids {
		if withState[i] != plain[i] {
			t.Errorf("pane %d: asking for state changed the text\nwith:    %q\nwithout: %q",
				i, tailOf(withState[i]), tailOf(plain[i]))
		}
		if !states[i].Read {
			t.Errorf("pane %d: no state came back", i)
		}
		if none[i].Read {
			t.Errorf("pane %d: state came back from a chain that asked for none: %+v", i, none[i])
		}
	}
}

// The state is the longest argument each pane adds to the chain, and tmux
// runs none of a command list it finds too long. A full chain of ids as long
// as the board's own still has to come back whole from one call, every pane
// with its state.
func TestAFullChainWithStateIsOneCommandList(t *testing.T) {
	requireTmux(t)
	socket := tmuxtest.Socket(t, "fullchain")
	driver, err := NewWithSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.CloseCaptureClients)
	// The sessions are made in one list of their own: Create is several
	// calls each, and the chain is what is under test, not the board's setup.
	ids := make([]string, captureChainMax)
	var create []string
	for i := range ids {
		// Eight hex digits, as the board names a session.
		ids[i] = fmt.Sprintf("%08x", 0xfc000000+i)
		if i > 0 {
			create = append(create, ";")
		}
		create = append(create, "new-session", "-d", "-s", sessionName(ids[i]), "-x", "200", "-y", "50", "cat")
	}
	if out, err := tmuxOn(socket, create...).CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	calls := func() int64 { return ExecCounts()["capture-pane"] + DirectCounts()["capture-pane"] }
	before := calls()
	captures := driver.CapturePanes(ids)
	if sent := calls() - before; sent != 1 {
		t.Fatalf("%d panes took %d command lists, want one", len(ids), sent)
	}
	for _, id := range ids {
		capture := captures[id]
		if capture.Err != nil || !capture.State.Read || capture.State.Width != 200 {
			t.Fatalf("pane %s came back err=%v state=%+v", id, capture.Err, capture.State)
		}
	}
}

func targetsOf(driver *Driver, ids []string) []string {
	targets := make([]string, len(ids))
	for i, id := range ids {
		targets[i] = driver.TargetName(id)
	}
	return targets
}

// Only a person counts as using a window: a client showing it that typed
// within viewerIdleAfter. The board's own control clients, clients on other
// windows and a terminal left attached and idle do not.
func TestCountViewers(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	recent := strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)
	stale := strconv.FormatInt(now.Add(-viewerIdleAfter-time.Minute).Unix(), 10)
	cases := []struct {
		name    string
		clients []string
		want    int
	}{
		{"a phone typing on it", []string{"0\t" + recent + "\t@4"}, 1},
		{"a desktop left on it for days", []string{"0\t" + stale + "\t@4"}, 0},
		{"a client on another window", []string{"0\t" + recent + "\t@9"}, 0},
		{"the board's control client", []string{"1\t" + recent + "\t@4"}, 0},
		{"one of each", []string{"0\t" + recent + "\t@4", "0\t" + stale + "\t@4", "1\t" + recent + "\t@4"}, 1},
	}
	for _, tc := range cases {
		if got := countViewers("@4", strings.Join(tc.clients, "\n"), now); got != tc.want {
			t.Errorf("%s: %d viewers, want %d", tc.name, got, tc.want)
		}
	}
}

// A person attached straight to a pinned session keeps their size while
// they use it, and a terminal left attached and idle holds nothing: the
// board pins through it, and reports the pin it held off from as drifted
// once its viewer goes idle.
func TestResizeWaitsOnlyForAnActiveViewer(t *testing.T) {
	driver := requireTmux(t)
	id := uniqueID("viewer")
	if err := driver.Create(id, "/tmp", "exec cat", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	size := func() string {
		t.Helper()
		out, err := driver.PaneState(id, "#{window_width}x#{window_height}")
		if err != nil {
			t.Fatalf("size: %v", err)
		}
		return strings.TrimSpace(out)
	}
	if err := driver.Resize(id, 60, 20); err != nil || size() != "60x20" {
		t.Fatalf("Resize with nobody attached: %v, window %s", err, size())
	}

	if err := driver.PrepareAttach(id); err != nil {
		t.Fatalf("PrepareAttach: %v", err)
	}
	terminal := tmuxtest.Socket(t, "viewer")
	tmuxOn(terminal, "kill-server").Run()
	t.Cleanup(func() { tmuxOn(terminal, "kill-server").Run() })
	if out, err := tmuxOn(terminal, "new-session", "-d", "-s", "phone", "-x", "54", "-y", "46",
		"tmux -L "+driver.socket+" attach-session -t ="+sessionName(id)).CombinedOutput(); err != nil {
		t.Fatalf("viewer terminal: %v: %s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.HasPrefix(size(), "54x") {
		if time.Now().After(deadline) {
			t.Fatalf("the viewer never sized the window: %s", size())
		}
		time.Sleep(20 * time.Millisecond)
	}
	viewed := size()
	if err := driver.Resize(id, 70, 20); err != nil || size() != viewed {
		t.Fatalf("Resize under an active viewer: %v, window %s, the viewer's is %s", err, size(), viewed)
	}
	if driver.PinDrifted(id) {
		t.Fatal("a window held off for its active viewer reads as drifted")
	}

	saved := viewerIdleAfter
	viewerIdleAfter = time.Second
	t.Cleanup(func() { viewerIdleAfter = saved })
	time.Sleep(2100 * time.Millisecond)
	if !driver.PinDrifted(id) {
		t.Fatal("a window held off for a viewer that has since gone idle does not read as drifted")
	}
	if err := driver.Resize(id, 70, 20); err != nil || size() != "70x20" {
		t.Fatalf("Resize past an idle viewer: %v, window %s, want 70x20", err, size())
	}
}
