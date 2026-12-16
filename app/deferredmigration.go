package app

import (
	"context"
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// migrationRetryEvery is how often a board whose migration is waiting on
// live older builds checks again. Each check reads the process table once.
const migrationRetryEvery = 30 * time.Second

// waitOutBlockedMigration applies a migration the board's start deferred
// (store.DeferBlockedMigrations) once the processes it waits on have gone,
// checking every interval, and logs what it waits on whenever that changes.
// A board that exited instead left the operator with no board until every
// older session had been restarted by hand. The returned stop ends the wait.
func waitOutBlockedMigration(dbPath string, blocked *store.LiveOlderBuildsError, every time.Duration, retry func(string) (*store.LiveOlderBuildsError, error)) (stop func()) {
	if blocked == nil {
		return func() {}
	}
	logBlocked(blocked)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		last := pids(blocked)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now, err := retry(dbPath)
			switch {
			case err != nil:
				logging.Warn("deferred state.db migration failed; trying again", "every", every.String(), logging.Err(err))
			case now == nil:
				logging.Info("deferred state.db migration applied: the older builds it waited on have gone", "store", dbPath)
				return
			case !slices.Equal(pids(now), last):
				logBlocked(now)
				last = pids(now)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func logBlocked(blocked *store.LiveOlderBuildsError) {
	procs := make([]string, 0, len(blocked.Processes))
	for _, proc := range blocked.Processes {
		procs = append(procs, proc.String())
	}
	logging.Warn("state.db migration deferred: the board runs on the current schema and applies it once these processes have gone",
		"store", blocked.Path, "migration", blocked.Migration, "processes", procs)
}

func pids(blocked *store.LiveOlderBuildsError) []int {
	out := make([]int, 0, len(blocked.Processes))
	for _, proc := range blocked.Processes {
		out = append(out, proc.PID)
	}
	slices.Sort(out)
	return out
}
