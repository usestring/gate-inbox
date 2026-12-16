package app

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// A board whose migration waits on live older builds keeps trying until
// they have gone, and then stops.
func TestABlockedMigrationIsRetriedUntilApplied(t *testing.T) {
	blocked := &store.LiveOlderBuildsError{Path: "state.db", Processes: []store.LiveProcess{{PID: 42}}}
	var calls atomic.Int32
	applied := make(chan struct{})
	retry := func(string) (*store.LiveOlderBuildsError, error) {
		if calls.Add(1) < 3 {
			return blocked, nil
		}
		close(applied)
		return nil, nil
	}
	stop := waitOutBlockedMigration("state.db", blocked, time.Millisecond, retry)
	defer stop()
	select {
	case <-applied:
	case <-time.After(10 * time.Second):
		t.Fatalf("the migration was retried %d times and never applied", calls.Load())
	}
	stop()
	if n := calls.Load(); n != 3 {
		t.Fatalf("retried %d times, want it to stop at the third, which applied it", n)
	}
}

// Nothing waiting starts nothing.
func TestNoBlockedMigrationStartsNoRetry(t *testing.T) {
	stop := waitOutBlockedMigration("state.db", nil, time.Millisecond, func(string) (*store.LiveOlderBuildsError, error) {
		t.Error("retried with nothing blocked")
		return nil, nil
	})
	stop()
}
