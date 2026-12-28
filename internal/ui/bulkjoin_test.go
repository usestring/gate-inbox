package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/store"
)

// pressEsc is esc pressed on the list.
func (m *Model) pressEsc() {
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	*m = *updated.(*Model)
}

// openQueue is a relaunch queue that admits launches as fast as they are
// asked for.
func openQueue(dir string) *launchpace.Pacer {
	return launchpace.New(dir, launchpace.Limits{MinGap: time.Nanosecond, MaxInFlight: 50}, nil)
}

// A second request while a run goes joins it rather than being dropped:
// its sessions queue behind the run's, less any already queued, the total
// grows and the status line says so; its running rows leave the archive at
// once; and every session comes back by the end.
func TestABulkRequestDuringARunJoinsIt(t *testing.T) {
	m := buildModel(t)
	first := deadRows(t, m, "", "one", "two", "three")
	later := deadRows(t, m, "", "four", "five")
	createSession(t, m, "filed", t.TempDir(), "")
	filed := sessionNamed(t, m, "filed")
	if err := m.store.SetArchived(filed.ID, true); err != nil {
		t.Fatal(err)
	}
	m.newPacer = func() *launchpace.Pacer { return openQueue(m.configDir()) }

	cmd := m.startBulk(bulkRequest{kind: bulkRevive, sessions: first})
	if m.bulk == nil || cmd == nil {
		t.Fatalf("no run started; status %q", m.errBar.text)
	}
	joined := m.startBulk(bulkRequest{
		kind:      bulkRestore,
		sessions:  append([]store.Session{first[2]}, later...),
		unarchive: []store.Session{filed},
	})
	if joined != nil {
		t.Fatal("the join started a second wait beside the run's own")
	}
	if m.bulk.total != 5 || len(m.bulk.queue) != 5 {
		t.Fatalf("run holds %d of %d after the join, want all five once", len(m.bulk.queue), m.bulk.total)
	}
	if line := ansi.Strip(m.bulkLine()); !strings.Contains(line, "relaunching 1 of 5") || !strings.Contains(line, "queued 2 more, restored 1 running") {
		t.Fatalf("status after the join = %q", line)
	}
	if sess, err := m.store.Get(filed.ID); err != nil || sess.Archived {
		t.Fatalf("the running row is still archived after the join (err %v)", err)
	}

	m.drainBulk(t, cmd)
	if got := liveCount(m, append(first, later...)); got != 5 {
		t.Fatalf("%d of 5 sessions came back; status %q", got, m.errBar.text)
	}
	if !strings.HasPrefix(m.errBar.text, "brought back 6") {
		t.Fatalf("status at the end = %q, want the five launches and the restore counted", m.errBar.text)
	}
}

// A row archived while it waits in a revive, then restored before its turn,
// comes back and out of the archive rather than being passed over.
func TestARestoreTakesOverARowArchivedWhileQueued(t *testing.T) {
	m := buildModel(t)
	sessions := deadRows(t, m, "", "one", "two", "three")
	m.newPacer = func() *launchpace.Pacer { return openQueue(m.configDir()) }

	cmd := m.startBulk(bulkRequest{kind: bulkRevive, sessions: sessions})
	if m.bulk == nil || cmd == nil {
		t.Fatalf("no run started; status %q", m.errBar.text)
	}
	if err := m.store.SetArchived(sessions[2].ID, true); err != nil {
		t.Fatal(err)
	}
	archived, err := m.store.Get(sessions[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	m.startBulk(bulkRequest{kind: bulkRestore, sessions: []store.Session{archived}})
	if m.bulk.total != 3 || len(m.bulk.queue) != 3 {
		t.Fatalf("run holds %d of %d after the restore, want the row once", len(m.bulk.queue), m.bulk.total)
	}

	m.drainBulk(t, cmd)
	if got := liveCount(m, sessions); got != 3 {
		t.Fatalf("%d of 3 sessions came back; status %q", got, m.errBar.text)
	}
	if sess, err := m.store.Get(archived.ID); err != nil || sess.Archived {
		t.Fatalf("the restored row is still archived (err %v)", err)
	}
}

// One esc on the list says how to stop the run and leaves it going; a second
// within the window stops it, and one that comes later only arms it again.
func TestBulkRunTakesTwoEscsToStop(t *testing.T) {
	m := buildModel(t)
	now := time.Date(2026, 12, 28, 2, 38, 11, 0, time.UTC)
	sessions := deadRows(t, m, "", "one", "two", "three")
	m.clock = func() time.Time { return now }
	m.newPacer = func() *launchpace.Pacer { return heldQueue(m.configDir()) }
	if cmd := m.startBulk(bulkRequest{kind: bulkRevive, sessions: sessions}); cmd == nil {
		t.Fatal("no run started")
	}

	m.pressEsc()
	if m.bulk == nil {
		t.Fatal("a single esc stopped the run")
	}
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "esc again to stop the 3 left") {
		t.Fatalf("status after one esc = %q", line)
	}

	now = now.Add(bulkEscWindow + time.Second)
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "esc twice stops") {
		t.Fatalf("status once the window passed = %q", line)
	}
	m.pressEsc()
	if m.bulk == nil {
		t.Fatal("an esc long after the first stopped the run")
	}
	now = now.Add(time.Second)
	m.pressEsc()
	if m.bulk != nil {
		t.Fatal("a second esc within the window left the run going")
	}
	if !strings.Contains(m.errBar.text, "stopped with 3 not started") || liveCount(m, sessions) != 0 {
		t.Fatalf("after two escs: status %q, %d started", m.errBar.text, liveCount(m, sessions))
	}
}

// While the run waits, the status card counts down to the next launch and
// says why it waits, above any other notice and in focus as on the list;
// each waiting row says it is queued and where.
func TestBulkRunShowsItsCountdownAndQueuedRows(t *testing.T) {
	m := buildModel(t)
	now := time.Date(2026, 12, 28, 2, 38, 11, 0, time.UTC)
	sessions := deadRows(t, m, "", "one", "two", "three")
	m.clock = func() time.Time { return now }
	m.newPacer = func() *launchpace.Pacer {
		return launchpace.New(m.configDir(), launchpace.Limits{MinGap: 30 * time.Second}, nil)
	}
	if _, _, err := m.relaunchPacer().Try("elsewhere"); err != nil {
		t.Fatal(err)
	}
	cmd := m.startBulk(bulkRequest{kind: bulkRevive, sessions: sessions})
	if cmd == nil {
		t.Fatal("no run started")
	}
	if line := ansi.Strip(m.bulkLine()); !strings.Contains(line, "reviving 1 of 3 · next starting") {
		t.Fatalf("status before the queue's first look = %q", line)
	}

	// The queue's own wait reports what it holds the launch for.
	answered := ask(cmd)
	deadline := time.Now().Add(10 * time.Second)
	for m.bulk.hold.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the wait never said what it was waiting on")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hold := m.bulk.hold.Load(); hold.Reason != launchpace.HoldStarting || hold.InFlight != 1 {
		t.Fatalf("hold = %+v, want the launch elsewhere still starting", hold)
	}
	m.bulk.hold.Store(&launchpace.Hold{Reason: launchpace.HoldGap, Until: now.Add(30 * time.Second)})
	if line := ansi.Strip(m.bulkLine()); !strings.Contains(line, "reviving 1 of 3 · next in 30s · esc twice stops") {
		t.Fatalf("status while the gap runs = %q", line)
	}
	now = now.Add(23 * time.Second)
	if line := ansi.Strip(m.bulkLine()); !strings.Contains(line, "next in 7s") {
		t.Fatalf("countdown 23s on = %q", line)
	}

	for _, tc := range []struct {
		hold launchpace.Hold
		want string
	}{
		{launchpace.Hold{Reason: launchpace.HoldBusy, Until: now.Add(12 * time.Second), Limit: 1, Room: launchpace.Room{Known: true, Busy: 0.85}}, "next in 12s, host busy (CPU 85%)"},
		{launchpace.Hold{Reason: launchpace.HoldStarting, Until: now.Add(80 * time.Second), InFlight: 4, Limit: 4}, "next when one of 4 starting reaches its prompt, at most 1m20s, up to 4 at once"},
		{launchpace.Hold{Reason: bulkHoldMemory, Until: now.Add(9 * time.Second)}, "held: host short of memory, retry in 9s"},
	} {
		m.bulk.hold.Store(&tc.hold)
		if line := ansi.Strip(m.bulkLine()); !strings.Contains(line, tc.want) {
			t.Errorf("status = %q, want %q", line, tc.want)
		}
	}

	// Another notice joins the card rather than replacing the run's line.
	m.errBar.text = "something else went wrong"
	for _, mode := range []mode{modeList, modeFocus} {
		m.mode = mode
		lines := strings.Split(ansi.Strip(m.statusLine()), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "reviving 1 of 3") || !strings.Contains(lines[1], "something else went wrong") {
			t.Fatalf("status card in mode %v = %q", mode, lines)
		}
	}
	m.mode = modeList
	m.errBar.text = ""

	m.width, m.height = 160, 40
	m.rebuildRows()
	view := ansi.Strip(m.View().Content)
	for name, want := range map[string]string{"one": "queued, next", "two": "queued #2", "three": "queued #3"} {
		row := ""
		for line := range strings.SplitSeq(view, "\n") {
			if strings.Contains(line, " "+name+" ") {
				row = line
			}
		}
		if !strings.Contains(row, want) {
			t.Errorf("row %s = %q, want it marked %q", name, row, want)
		}
	}

	m.pressEsc()
	m.pressEsc()
	updated, _ := m.Update(awaitAnswer(t, answered))
	*m = *updated.(*Model)
	if strings.Contains(ansi.Strip(m.View().Content), "queued #") {
		t.Fatal("rows still read queued after the run stopped")
	}
}

// The end of a run names its failures, a few at most, with a count.
func TestBulkRunNamesItsFailures(t *testing.T) {
	m := buildModel(t)
	run := &bulkRun{kind: bulkRevive, cancel: func() {}, launched: 18}
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon"} {
		run.fail(store.Session{Name: name}, errString("no such directory"))
	}
	m.bulk = run
	m.finishBulk()
	want := "revived 18, 5 failed: alpha (no such directory), beta (no such directory), gamma (no such directory) and 2 more"
	if m.errBar.text != want || m.errBar.worked() {
		t.Fatalf("status = %q, want %q as a failure", m.errBar.text, want)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
