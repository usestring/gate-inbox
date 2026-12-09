package ui

import (
	"errors"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
)

// storedOnDisk reads a setting from a second store on the same file, so it
// sees what was written and not what the board's store still has queued.
func storedOnDisk(t *testing.T, path, key string) string {
	t.Helper()
	other, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer other.Close()
	value, err := other.Setting(key)
	if err != nil {
		t.Fatalf("Setting(%s): %v", key, err)
	}
	return value
}

// A preference key writes a setting on the event loop. Written straight to
// the store's one connection, it would wait for as long as a poll pass held
// that connection. Queued, the key takes effect at once, the board reads the
// new value back, and the value reaches the file once the connection is free.
func TestTogglingASettingDoesNotWaitOnTheStore(t *testing.T) {
	m, path := buildModelWithStorePath(t)
	bindTestKey(t, m, keymap.RecentSort, "%")

	updateWhileBlocked(t, m, key("%"))
	if m.listSort != listSortRecent {
		t.Fatalf("the sort key left the sort at %q", m.listSort)
	}
	if got := storedListSort(m.store); got != listSortRecent {
		t.Fatalf("the board reads the sort back as %q right after setting it", got)
	}

	m.store.FlushWrites()
	if got := storedOnDisk(t, path, listSortSetting); got != listSortRecent {
		t.Fatalf("the sort was never written: the file holds %q", got)
	}
}

// Another process holding SQLite's write lock makes a write wait up to
// busy_timeout however free the store's own connection is. The key still
// answers within a frame, and the write lands once the lock is let go.
func TestASettingKeyDoesNotWaitOnAnotherWriter(t *testing.T) {
	needsQuietBox(t)
	m, path := buildModelWithStorePath(t)
	bindTestKey(t, m, keymap.RecentSort, "%")
	// TestMain lengthens the wait for the rest of the suite; this test needs
	// the board's.
	m.storeWriteWait = 20 * time.Millisecond
	holdTheWriteLock(t, path)

	started := time.Now()
	updated, _ := m.Update(key("%"))
	*m = *updated.(*Model)
	painted := m.frame()
	latency := time.Since(started)
	t.Logf("sort keypress + frame: %v (another writer holds the database for %v)",
		latency.Round(time.Microsecond), heldWrite)

	if latency > keyLatencyBudget {
		t.Fatalf("the sort keypress and its frame took %v while another writer held the database for %v: the write is still on the event loop",
			latency, heldWrite)
	}
	if painted == "" {
		t.Fatal("no frame was painted")
	}
	if m.listSort != listSortRecent {
		t.Fatal("the keypress did not change the sort, so this proves nothing about its cost")
	}
	m.store.FlushWrites()
	if got := storedOnDisk(t, path, listSortSetting); got != listSortRecent {
		t.Fatalf("the sort was never written: the file holds %q", got)
	}
}

// A write the loop stopped waiting for can still fail. Its error has no
// caller left to return to, so it reaches the error bar as a message.
func TestALateWriteFailureReachesTheErrorBar(t *testing.T) {
	m := buildModel(t)
	m.storeWriteWait = time.Millisecond
	watch := m.watchWriteFailures()

	release, err := m.store.Hold(t.Context())
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	if err := m.queueSetting(listSortSetting, listSortRecent); err != nil {
		t.Fatalf("queueSetting: %v", err)
	}
	if landed, err := m.store.Queue(m.writeWait(), func() error { return errors.New("the disk is full") }); landed || err != nil {
		t.Fatalf("Queue = %v, %v behind a held connection; want not landed, no error", landed, err)
	}
	release()

	delivered := make(chan any, 1)
	go func() { delivered <- watch() }()
	var msg any
	select {
	case msg = <-delivered:
	case <-time.After(loopDeadline):
		t.Fatal("the failure never reached the board")
	}
	failed, ok := msg.(writeFailedMsg)
	if !ok {
		t.Fatalf("the watch delivered %T, want writeFailedMsg", msg)
	}
	_, next := m.Update(failed)
	if m.errBar.text != "the disk is full" {
		t.Fatalf("the error bar reads %q", m.errBar.text)
	}
	if next == nil {
		t.Fatal("the board stopped watching for failures after the first")
	}
}
