package app

import (
	"context"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// migrationRetry is how often a board whose migration live older builds
// held looks again. Each look reads the process table, so not every poll.
const migrationRetry = time.Minute

// migrateWhenClear starts applying, in the background, a migration that
// live older builds held when the board opened state.db at path, and returns
// what stops it. The board does not wait for it: on 2026-12-16 it refused
// to start while any session's older MCP server was live, which lasts until
// every session restarts. It runs on the schema it found instead, with what
// the held migrations add switched off, and the migration lands once the
// last older build has gone.
func migrateWhenClear(path string) (stop func()) {
	held := store.DeferredMigration(path)
	if held == nil {
		return func() {}
	}
	logging.Warn("state.db left at its schema version while older gate-inbox builds use it; "+
		"what the pending migrations add is off until it is applied, which happens on its own once they have gone",
		"store", path, "held", held.Error())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := store.MigrateWhenClear(ctx, path, migrationRetry, func(err error) {
			logging.Warn("state.db migration failed; trying again", "store", path, "err", err)
		})
		if err == nil {
			logging.Info("state.db migrated now that no older gate-inbox build uses it", "store", path)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
