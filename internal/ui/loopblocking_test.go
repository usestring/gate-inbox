package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tracetest"
)

// The board froze three times in one day, each time for longer than the
// watchdog's 20 seconds, and each dump showed the event loop parked on
// somebody else's work:
//
//   - an adopt tick reading a setting (store.Setting) while a poll pass held
//     the store's one connection: 27 seconds;
//   - the child sweep's landing ending a finished child (killPanes) behind
//     the poller's lock while that same pass held it for its 43-second tmux
//     capture.
//
// A slow store or a slow tmux server may delay what these messages bring
// back. It may not hold the loop. So each test here holds both -- the
// store's connection and the poller's lock, the way a slow pass does -- and
// fails if Update does not come back.

// loopDeadline is how long Update may take on a message whose work is meant
// to be in a command. Generous, because CI machines are loaded; anything that
// waits on a held lock waits for ever, so the margin costs nothing.
const loopDeadline = 10 * time.Second

// updateWhileBlocked runs one message through Update with the store's
// connection and the poller's lock both held, and fails if Update waited on
// either or forked tmux. It returns the command Update handed back, for the
// test to run once they are released.
func updateWhileBlocked(t *testing.T, m *Model, msg tea.Msg) tea.Cmd {
	t.Helper()
	return onLoopWhileBlocked(t, m, fmt.Sprintf("Update(%T)", msg), func() tea.Cmd {
		_, cmd := m.Update(msg)
		return cmd
	})
}

// onLoopWhileBlocked is updateWhileBlocked for a call the loop makes that is
// not a whole message, such as arming a sweep a refresh found due. what names
// the call in a failure.
func onLoopWhileBlocked(t *testing.T, m *Model, what string, call func() tea.Cmd) tea.Cmd {
	t.Helper()
	release, err := m.store.Hold(context.Background())
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	m.poller.runMu.Lock()
	// TestMain lengthens the board's write wait so other tests read their
	// writes straight back; here the store is held, so a write must stop
	// waiting the way the board's does. Writes queued now land once the
	// store is released, and a test that reads them afterwards flushes first.
	wait := m.storeWriteWait
	m.storeWriteWait = 10 * time.Millisecond
	unblock := func() {
		m.storeWriteWait = wait
		release()
		m.poller.runMu.Unlock()
	}
	read := tracetest.Capture(t)

	done := make(chan tea.Cmd, 1)
	go func() {
		done <- call()
	}()
	var cmd tea.Cmd
	select {
	case cmd = <-done:
	case <-time.After(loopDeadline):
		// Let it finish before the test returns, so it does not run on into
		// the next test's model.
		unblock()
		<-done
		t.Fatalf("%s did not return in %v with the store and the poller's lock held: it waits on one of them on the event loop", what, loopDeadline)
	}
	unblock()
	for _, span := range read() {
		if strings.HasPrefix(span.Name, "tmux.") {
			t.Errorf("%s forked tmux on the event loop (%s)", what, span.Name)
		}
	}
	return cmd
}

// The 11:22 stack: adoptScan -> newAdoptRun -> loadPaneDecisions ->
// store.Setting, on the loop, behind a poll pass.
func TestAnAdoptTickDoesNotWaitOnTheStore(t *testing.T) {
	m := buildModel(t)
	m.adoptBusy = false
	if m.newAdoptRun() == nil {
		t.Fatal("this model has nothing to adopt with, so the tick takes a branch that never scans")
	}
	if cmd := updateWhileBlocked(t, m, adoptTickMsg{}); cmd == nil {
		t.Fatal("the tick armed no scan")
	}
	if !m.adoptBusy {
		t.Fatal("the tick did not send a scan out")
	}
}

// The 11:51 stack: applyChildSweep -> retireFinishedChildren ->
// archiveSessions -> killPanes -> reflowSessions, on the loop, waiting for
// the poller's lock.
//
// The landing may only decide. The kill, the capture kept for the archive
// and the store writes are the command's, and the row leaves the board when
// that command lands.
func TestAChildSweepLandingDoesNotWaitOnTheStoreOrThePoller(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	relayRest(t, m, parent, kid, true)
	answer := armChildSweep(t, m)()
	msg, ok := answer.(childSweptMsg)
	if !ok || len(msg.retire) != 1 {
		t.Fatalf("the sweep answered %#v, want one finished child to retire", answer)
	}

	teardown := updateWhileBlocked(t, m, msg)
	if teardown == nil {
		t.Fatal("the landing sent no teardown for the finished child")
	}
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived || !m.tmux.Exists(kid.ID) {
		t.Fatalf("the child was ended on the loop, before the teardown ran: %+v, %v", row, err)
	}
	if cmd := m.sweepFinishedChildren(); cmd != nil {
		t.Fatal("a second sweep went out while the first one's teardown was still running")
	}

	retired, ok := teardown().(childRetiredMsg)
	if !ok {
		t.Fatal("the teardown did not answer with childRetiredMsg")
	}
	m.Update(retired)
	row, err := m.store.Get(kid.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !row.Archived || m.tmux.Exists(kid.ID) {
		t.Fatalf("the teardown did not end and file the child: archived=%t, pane up=%t", row.Archived, m.tmux.Exists(kid.ID))
	}
	if onBoard, _ := m.sessionByID(kid.ID); !onBoard.Archived {
		t.Fatal("the child is still on the board after its teardown landed")
	}
	if cmd := m.sweepFinishedChildren(); cmd == nil {
		t.Fatal("the next sweep never came back after the teardown landed")
	}
}

// The teardown now runs a moment after the landing chose the child. A child
// sent a follow-up in that moment is working again, and must not be ended.
func TestAChildBackAtWorkBeforeItsTeardownRunsIsLeftAlone(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	relayRest(t, m, parent, kid, true)
	msg, ok := armChildSweep(t, m)().(childSweptMsg)
	if !ok || len(msg.retire) != 1 {
		t.Fatalf("the sweep answered %#v, want one finished child to retire", msg)
	}
	_, teardown := m.Update(msg)
	if teardown == nil {
		t.Fatal("the landing sent no teardown for the finished child")
	}
	if err := m.store.UpdateStatus(kid.ID, status.Working); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	retired, ok := teardown().(childRetiredMsg)
	if !ok {
		t.Fatal("the teardown did not answer with childRetiredMsg")
	}
	m.Update(retired)
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived || !m.tmux.Exists(kid.ID) {
		t.Fatalf("the teardown ended a child that had gone back to work: %+v, %v", row, err)
	}
}

// The retention sweep ran on the loop from the refresh that found it due,
// every 30 minutes and on the first poll after startup: the expired rows'
// listing, a kill and the hook files for each, the group prune and the walk
// of the hooks directory. A week away leaves a backlog at two tmux forks a
// row, and the board stood still through all of it.
//
// Arming the sweep may only decide. The rest is the command's, and the rows
// leave the board when it lands.
func TestTheArchiveSweepDoesNotWaitOnTheStoreOrTmux(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "old", t.TempDir(), "")
	old := sessionNamed(t, m, "old")
	// Filed away with its pane still up, so the sweep has a kill to make. No
	// refresh follows: a poll puts an archived row with a running pane back.
	if err := m.store.SetArchived(old.ID, true); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}
	// createSession's refreshes armed the startup sweep, and a test never
	// runs what a refresh hands back. This test drives its own.
	m.archiveSweeping = false

	sweep := onLoopWhileBlocked(t, m, "sweepArchivesBefore", func() tea.Cmd {
		return m.sweepArchivesBefore(time.Now().Add(time.Hour))
	})
	if sweep == nil {
		t.Fatal("no sweep went out")
	}
	if _, err := m.store.Get(old.ID); err != nil || !m.tmux.Exists(old.ID) {
		t.Fatalf("the expired row was deleted on the loop, before the sweep ran: %v", err)
	}
	m.archiveSweptAt = time.Time{}
	if cmd := m.sweepExpiredArchives(); cmd != nil {
		t.Fatal("a second sweep went out while the first was still running")
	}

	swept, ok := sweep().(archiveSweptMsg)
	if !ok || len(swept.deleted) != 1 || swept.deleted[0] != old.ID {
		t.Fatalf("the sweep answered %#v, want the expired row deleted", swept)
	}
	updateWhileBlocked(t, m, swept)
	if _, err := m.store.Get(old.ID); err == nil || m.tmux.Exists(old.ID) {
		t.Fatalf("the sweep left the expired row behind: row err %v, pane up %t", err, m.tmux.Exists(old.ID))
	}
	if _, onBoard := m.sessionByID(old.ID); onBoard {
		t.Fatal("the expired row is still on the board after the sweep landed")
	}
	if m.errBar.text != "" {
		t.Fatalf("the sweep reported %q", m.errBar.text)
	}
	if cmd := m.sweepExpiredArchives(); cmd == nil {
		t.Fatal("the next sweep never came back after this one landed")
	}
}

// The sweep now deletes a moment after it listed what had expired, and the
// board takes keys in that moment. A row restored from the archive meanwhile
// is the operator's again, and must not be deleted.
func TestARowRestoredBeforeTheArchiveSweepReachesItIsLeftAlone(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "back", t.TempDir(), "")
	back := sessionNamed(t, m, "back")
	if err := m.store.SetArchived(back.ID, true); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}
	cutoff := time.Now().Add(time.Hour)
	listed, err := m.store.ExpiredArchives(cutoff)
	if err != nil || len(listed) != 1 {
		t.Fatalf("ExpiredArchives = %v, %v; want the archived row", listed, err)
	}
	if err := m.store.SetArchived(back.ID, false); err != nil {
		t.Fatalf("restore: %v", err)
	}

	swept := m.teardown().deleteExpired(listed, cutoff)
	if swept.err != nil || len(swept.deleted) != 0 {
		t.Fatalf("the sweep answered %#v, want nothing deleted", swept)
	}
	if row, err := m.store.Get(back.ID); err != nil || row.Archived || !m.tmux.Exists(back.ID) {
		t.Fatalf("the sweep took a row restored after it listed: %+v, %v", row, err)
	}
}

// Every refresh asked the store for the queue heads on the loop, to resume
// held snippets, whether or not any were held. A refresh is every poll pass,
// so this was the most frequent store read the loop made, and it queued on
// the same connection the slow pass was holding.
func TestARoutineRefreshDoesNotWaitOnTheStore(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "watched", t.TempDir(), "")
	loadStoredRows(t, m)
	m.width, m.height = 120, 40
	// The first refresh restores what earlier runs left held, once, and
	// re-registers adopted panes; the one under test is a routine pass.
	m.Update(refreshMsg{sessions: m.sessions, listedAt: time.Now()})
	if len(m.heldSnippets) != 0 {
		t.Fatal("this board has held snippets, so the refresh takes the branch that must read the queue")
	}
	updateWhileBlocked(t, m, refreshMsg{sessions: m.sessions, listedAt: time.Now()})
}
