package tmux

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
)

// captureAll runs every capture path the board has against one server and
// returns what each handed back, without the time it was taken.
func captureAll(t *testing.T, d *Driver, socket string, ids, panes []string) map[string]string {
	t.Helper()
	got := map[string]string{}
	record := func(key string, c Capture) {
		got[key] = fmt.Sprintf("%q state=%+v err=%v", c.Text, c.State, c.Err)
	}
	for id, c := range d.CapturePanes(ids) {
		record("CapturePanes "+id, c)
	}
	// The sweep's chain, with a closed pane in the middle of it.
	swept := []string{panes[0], "%9999", panes[1], panes[2]}
	for pane, c := range d.CaptureScrollback(socket, swept, 200) {
		record("CaptureScrollback "+pane, c)
	}
	for pane, c := range d.CaptureJoinedVisible(socket, panes) {
		record("CaptureJoinedVisible "+pane, c)
	}
	text, err := d.CapturePane(ids[0])
	record("CapturePane", Capture{Text: text, Err: err})
	text, err = d.CaptureRegion(ids[0], -20, 5)
	record("CaptureRegion", Capture{Text: text, Err: err})
	text, err = d.CaptureJoinedHistory(ids[1], 300)
	record("CaptureJoinedHistory", Capture{Text: text, Err: err})
	return got
}

// Every capture path gives the same text, state and error over the direct
// client as over a fork, and takes the direct client to do it.
func TestCapturesOverTheDirectClientMatchTheFork(t *testing.T) {
	d, socket, panes := captureServer(t, "dcapdirect", 3)
	ids := []string{"dcapdirect00", "dcapdirect01", "dcapdirect02"}
	before := serverPID(t, d, socket)

	t.Setenv(directKillSwitch, "0")
	ResetExecCounts()
	forked := captureAll(t, d, socket, ids, panes)
	if n := DirectCounts()["capture-pane"]; n != 0 {
		t.Fatalf("with %s=0 the direct client carried %d captures", directKillSwitch, n)
	}

	t.Setenv(directKillSwitch, "1")
	ResetExecCounts()
	direct := captureAll(t, d, socket, ids, panes)
	if n := ExecCounts()["capture-pane"]; n != 0 {
		t.Fatalf("%d captures forked with the direct client on (direct %v)", n, DirectCounts())
	}
	if DirectCounts()["capture-pane"] == 0 {
		t.Fatalf("no capture went over the direct client: forks %v", ExecCounts())
	}

	for _, key := range slices.Sorted(maps.Keys(forked)) {
		if direct[key] != forked[key] {
			t.Errorf("%s:\n direct: %s\n   fork: %s", key, direct[key], forked[key])
		}
	}
	if len(direct) != len(forked) {
		t.Errorf("direct answered %d captures, the fork %d", len(direct), len(forked))
	}
	if after := serverPID(t, d, socket); after != before {
		t.Fatalf("server pid %d -> %d: the server restarted under the captures", before, after)
	}
}

// Each capture is its own connection, so concurrent callers reading whole
// histories, each several writes long, cannot cross or cut each other's
// replies.
func TestConcurrentDirectCapturesKeepTheirOwnReplies(t *testing.T) {
	d, _, panes := captureServer(t, "dcapconc", 2)
	// The pane id leads each reply, because both panes hold the same text.
	argv := func(pane string) []string {
		return d.args("display-message", "-p", "-t", pane, "#{pane_id}", ";",
			"capture-pane", "-p", "-e", "-S", "-", "-t", pane)
	}
	want := map[string][]byte{}
	for _, pane := range panes {
		want[pane] = runRef(t, d, argv(pane)).stdout
	}
	ResetExecCounts()
	errs := make(chan error, 32)
	for g := range 32 {
		pane := panes[g%len(panes)]
		go func() {
			for range 50 {
				out, err := d.output(argv(pane))
				if err == nil && !bytes.Equal(out, want[pane]) {
					err = fmt.Errorf("pane %s answered %d bytes starting %.40q, want %d starting %.40q",
						pane, len(out), out, len(want[pane]), want[pane])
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
	if got := DirectTotal(); got != 32*50 {
		t.Fatalf("direct command lists = %d, want %d (forks %v)", got, 32*50, ExecCounts())
	}
}

// Over a control client tmux keeps every capture reply it sends (see the
// note above CaptureScrollback); over the direct client each capture is a
// client that exits, and the server must give its reply back. This runs
// enough captures that a leak of even a tenth of a reply would show.
//
// Skipped by default, like TestCaptureRetentionOverThePipe: it starts its
// own server and runs 200,000 captures. GATE_INBOX_ARENA_PROBE=1 to run it.
func TestCaptureRetentionOverTheDirectClient(t *testing.T) {
	if os.Getenv("GATE_INBOX_ARENA_PROBE") == "" {
		t.Skip("GATE_INBOX_ARENA_PROBE unset")
	}
	d, socket, panes := captureServer(t, "dcapretain", 1)
	pid := serverPID(t, d, socket)
	argv := d.args("capture-pane", "-p", "-e", "-t", panes[0])
	reply, err := d.output(argv)
	if err != nil {
		t.Fatal(err)
	}
	const n = 200_000
	ResetExecCounts()
	first := rssKB(t, pid)
	for i := 1; i <= n; i++ {
		if _, err := d.output(argv); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
		if i%(n/10) == 0 {
			t.Logf("%7d captures: server RSS %d kB", i, rssKB(t, pid))
		}
	}
	last := rssKB(t, pid)
	if got := DirectCounts()["capture-pane"]; got != n {
		t.Fatalf("direct captures = %d, want %d (forks %v)", got, n, ExecCounts())
	}
	perCapture := float64(last-first) / n
	t.Logf("%d captures of %d bytes: server RSS %d -> %d kB, %.4f kB a capture", n, len(reply), first, last, perCapture)
	// A control client retains the whole reply, about 4 kB here; a fork
	// retains about 0.01 kB.
	if perCapture > 0.05 {
		t.Fatalf("the server kept %.4f kB a capture over the direct client", perCapture)
	}
}
