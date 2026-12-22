package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// holdStore takes the store's one connection until the test releases it or
// ends.
func holdStore(t *testing.T, st *Store) (release func()) {
	t.Helper()
	held, err := st.Hold(context.Background())
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	var once sync.Once
	release = func() { once.Do(held) }
	t.Cleanup(release)
	return release
}

// queueWithin runs Queue on its own goroutine and fails the test if it has
// not returned by readDeadline.
func queueWithin(t *testing.T, queue func() (bool, error)) (landed bool, err error) {
	t.Helper()
	type result struct {
		landed bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		landed, err := queue()
		done <- result{landed, err}
	}()
	select {
	case got := <-done:
		return got.landed, got.err
	case <-time.After(readDeadline):
		t.Fatalf("queueing a write did not return in %v while the store's connection was held", readDeadline)
		return false, nil
	}
}

// The event loop queues a setting while a poll pass holds the store's
// connection. It gets control back once its wait runs out, reads the setting
// it just made, and the setting is in the file once the connection is free.
func TestAQueuedSettingDoesNotWaitOnTheHeldConnection(t *testing.T) {
	st := newTestStore(t)
	release := holdStore(t, st)

	landed, err := queueWithin(t, func() (bool, error) {
		return st.QueueSetting(20*time.Millisecond, "default_tool", "claude")
	})
	if landed || err != nil {
		t.Fatalf("QueueSetting = %v, %v with the connection held; want not landed, no error", landed, err)
	}
	// The second value for the key is what reads answer, before either lands
	// and after the first does.
	if _, err := st.QueueSetting(0, "default_tool", "codex"); err != nil {
		t.Fatalf("QueueSetting: %v", err)
	}
	if got, err := st.Setting("default_tool"); err != nil || got != "codex" {
		t.Fatalf("Setting while queued = %q, %v; want the value just queued", got, err)
	}

	release()
	st.FlushWrites()
	if _, queued := st.writes.pendingSetting("default_tool"); queued {
		t.Fatal("the setting is still answered from the queue after FlushWrites")
	}
	if got, err := st.Setting("default_tool"); err != nil || got != "codex" {
		t.Fatalf("Setting after the writes landed = %q, %v; want codex", got, err)
	}
}

// Writes land in the order they were queued, whether or not anyone waited.
func TestQueuedWritesLandInOrder(t *testing.T) {
	st := newTestStore(t)
	release := holdStore(t, st)

	var mu sync.Mutex
	var order []int
	for i := range 20 {
		if _, err := st.Queue(0, func() error {
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			return st.SetSetting("last", string(rune('a'+i)))
		}); err != nil {
			t.Fatalf("Queue %d: %v", i, err)
		}
	}
	release()
	st.FlushWrites()

	mu.Lock()
	defer mu.Unlock()
	for i, got := range order {
		if got != i {
			t.Fatalf("writes landed in order %v", order)
		}
	}
	if len(order) != 20 {
		t.Fatalf("%d of 20 writes landed", len(order))
	}
	if got, _ := st.Setting("last"); got != "t" {
		t.Fatalf("last setting = %q, want the last write's", got)
	}
}

// Once one caller has stopped waiting, the writes ahead of the next caller's
// are stuck, so it does not wait either: a loop that queues several writes
// behind a held connection pays for one wait, not one per write.
func TestAStalledQueueStopsWaiting(t *testing.T) {
	st := newTestStore(t)
	holdStore(t, st)

	if landed, _ := queueWithin(t, func() (bool, error) {
		return st.QueueSetting(10*time.Millisecond, "a", "1")
	}); landed {
		t.Fatal("a write landed while the connection was held")
	}
	started := time.Now()
	if landed, _ := queueWithin(t, func() (bool, error) {
		return st.QueueSetting(time.Hour, "b", "2")
	}); landed {
		t.Fatal("a write landed while the connection was held")
	}
	if waited := time.Since(started); waited > readDeadline/2 {
		t.Fatalf("the second write waited %v behind a stalled queue", waited)
	}
}

// A write queued with no wait was never waited for, so it must not tell the
// next caller that the queue is stuck: that caller still waits for its own.
func TestAWriteQueuedWithoutWaitingDoesNotStallTheQueue(t *testing.T) {
	st := newTestStore(t)
	release := holdStore(t, st)

	if landed, err := st.Queue(0, func() error { return st.SetSetting("a", "1") }); landed || err != nil {
		t.Fatalf("Queue(0) = %v, %v behind a held connection; want not landed, no error", landed, err)
	}
	time.AfterFunc(20*time.Millisecond, release)
	landed, err := queueWithin(t, func() (bool, error) {
		return st.QueueSetting(time.Hour, "b", "2")
	})
	if !landed || err != nil {
		t.Fatalf("QueueSetting after a no-wait write = %v, %v; want it to wait and land", landed, err)
	}
}

// A write that fails within the wait returns its error to its caller. One
// that fails after the caller stopped waiting has no caller left, so its
// error goes to WriteFailures.
func TestAWriteFailureReachesItsCallerOrWriteFailures(t *testing.T) {
	st := newTestStore(t)
	failures := st.WriteFailures()
	soon := errors.New("failed in time")
	if landed, err := st.Queue(time.Minute, func() error { return soon }); !landed || !errors.Is(err, soon) {
		t.Fatalf("Queue = %v, %v; want landed with its error", landed, err)
	}

	release := holdStore(t, st)
	if _, err := st.QueueSetting(0, "a", "1"); err != nil {
		t.Fatalf("QueueSetting: %v", err)
	}
	late := errors.New("failed late")
	if landed, err := st.Queue(0, func() error { return late }); landed || err != nil {
		t.Fatalf("Queue behind a held connection = %v, %v; want not landed, no error", landed, err)
	}
	release()

	select {
	case err := <-failures:
		if !errors.Is(err, late) {
			t.Fatalf("WriteFailures delivered %v, want the late failure alone", err)
		}
	case <-time.After(readDeadline):
		t.Fatal("the late failure never reached WriteFailures")
	}
	st.FlushWrites()
	select {
	case err := <-failures:
		t.Fatalf("WriteFailures delivered %v as well", err)
	default:
	}
}

// The queue's goroutine has no terminal to restore, so a panicking write
// fails like any other and the writes behind it still land.
func TestAPanickingWriteFailsWithoutStoppingTheQueue(t *testing.T) {
	st := newTestStore(t)
	if landed, err := st.Queue(time.Minute, func() error { panic("boom") }); !landed || err == nil {
		t.Fatalf("Queue of a panicking write = %v, %v; want landed with an error", landed, err)
	}
	if landed, err := st.QueueSetting(time.Minute, "a", "1"); !landed || err != nil {
		t.Fatalf("QueueSetting after the panic = %v, %v", landed, err)
	}
}

// A board that quits right after changing a preference still saves it, and
// nothing queued after Close is lost without its caller knowing.
func TestClosingAStoreLandsItsQueuedWrites(t *testing.T) {
	path := filepath.Join(tmuxtest.ScratchDir(t), "test.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	gate := make(chan struct{})
	if _, err := st.Queue(0, func() error { <-gate; return nil }); err != nil {
		t.Fatalf("Queue: %v", err)
	}
	if landed, err := st.QueueSetting(0, "default_tool", "codex"); landed || err != nil {
		t.Fatalf("QueueSetting behind a running write = %v, %v", landed, err)
	}
	time.AfterFunc(20*time.Millisecond, func() { close(gate) })
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := st.Queue(time.Minute, func() error { return nil }); !errors.Is(err, errStoreClosed) {
		t.Fatalf("Queue after Close = %v, want errStoreClosed", err)
	}
	if _, open := <-st.WriteFailures(); open {
		t.Fatal("WriteFailures is still open after Close")
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer reopened.Close()
	if got, err := reopened.Setting("default_tool"); err != nil || got != "codex" {
		t.Fatalf("Setting after reopening = %q, %v; want the write queued before Close", got, err)
	}
}
