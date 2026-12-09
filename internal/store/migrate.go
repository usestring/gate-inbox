package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
)

// embeddedMigrations are state.db's schema changes, one numbered goose file
// each, applied in order. docs/state-db-migrations.md has how to write one.
//
//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// migrationSource is the set Open applies. Tests swap in a longer one to
// exercise steps past the baseline.
var migrationSource = func() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}()

const (
	// BaselineVersion is the migration holding the schema as it stood when
	// state.db moved to versioned migrations. A database from an older build
	// is brought there by the legacy step and stamped at it without running
	// it; nothing steps down past it.
	BaselineVersion int64 = 1

	// versionTable is where goose records each migration applied.
	versionTable = goose.DefaultTablename

	// lockWait is how long an Open waits for another process's migration to
	// finish before giving up. A migration that takes longer than this has
	// hung, and failing names the lock rather than hanging every hook and
	// MCP server behind it.
	lockWait = 2 * time.Minute
)

// KnownVersion is the newest migration this build carries: the version it
// brings every database it opens to, and the newest it will write to.
func KnownVersion() int64 {
	var known int64
	entries, _ := fs.ReadDir(migrationSource, ".")
	for _, entry := range entries {
		if version, err := goose.NumericComponent(entry.Name()); err == nil {
			known = max(known, version)
		}
	}
	return known
}

// SchemaTooNewError is a database a newer build has migrated past what this
// one knows. That build may have moved data this one would write in the old
// place, so Open refuses rather than run on it.
type SchemaTooNewError struct {
	Path    string
	Version int64 // the database's
	Known   int64 // this build's newest
}

func (e *SchemaTooNewError) Error() string {
	return fmt.Sprintf("%s is at schema version %d, newer than this gate-inbox build knows (%d), so it will not write to it. "+
		"Run the newer build again, or step the database back with the board stopped: "+
		"`gate-inbox db down --to %d` from the newer build, or `gate-inbox db rollback <snapshot>` "+
		"with a snapshot taken at version %d or older (`gate-inbox db backups` lists them)",
		e.Path, e.Version, e.Known, e.Known, e.Known)
}

// schemaState is what a database records about its own migrations.
type schemaState struct {
	// Version is the newest migration applied, 0 for a database goose has
	// never stamped.
	Version int64
	// Tracked is whether goose's version table exists.
	Tracked bool
	// Empty is a database with no tables of its own: a file just created.
	Empty bool
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readSchemaState(ctx context.Context, q querier) (schemaState, error) {
	var tables, tracked int
	err := q.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE name = ?)
		FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`, versionTable).Scan(&tables, &tracked)
	if err != nil {
		return schemaState{}, err
	}
	state := schemaState{Tracked: tracked > 0, Empty: tables == tracked}
	if state.Tracked {
		var version sql.NullInt64
		if err := q.QueryRowContext(ctx, `SELECT max(version_id) FROM `+versionTable).Scan(&version); err != nil {
			return schemaState{}, err
		}
		state.Version = version.Int64
	}
	return state, nil
}

// upToDate reports whether the database needs no migration, and refuses one
// newer than this build.
func (state schemaState) upToDate(path string, known int64) (bool, error) {
	if state.Version > known {
		return false, &SchemaTooNewError{Path: path, Version: state.Version, Known: known}
	}
	return state.Tracked && state.Version == known, nil
}

// legacy is a database an older build wrote, before goose stamped it.
func (state schemaState) legacy() bool {
	return !state.Empty && state.Version < BaselineVersion
}

// migrate brings the database to KnownVersion, or refuses one past it. It
// reports whether this call did the work.
//
// The board, every session's MCP server and the CLI verbs all open state.db,
// and whichever starts first on a new build finds the migrations pending.
// Each one checks the version without a lock, which is the whole cost when
// nothing is pending. Otherwise it takes an flock on a file beside the
// database, reads the version again, and only then snapshots and migrates;
// the others wait on the flock and then find nothing left to do.
//
// goose's own locking does not cover this: its session lockers are a Postgres
// advisory lock and a MySQL GET_LOCK, and SQLite has neither. Each migration
// still runs in its own transaction, which BEGIN IMMEDIATE (_txlock) makes
// take the write lock up front.
func (s *Store) migrate(ctx context.Context) (bool, error) {
	known := KnownVersion()
	state, err := readSchemaState(ctx, s.db)
	if err != nil {
		return false, err
	}
	if done, err := state.upToDate(s.path, known); done || err != nil {
		return false, err
	}
	unlock, err := lockSchema(s.path, lockWait)
	if err != nil {
		return false, err
	}
	defer unlock()
	// The process that held the lock may have done the work already.
	if state, err = readSchemaState(ctx, s.db); err != nil {
		return false, err
	}
	if done, err := state.upToDate(s.path, known); done || err != nil {
		return false, err
	}
	if !state.Empty {
		// VACUUM INTO refuses to run inside a transaction, so the snapshot
		// is taken here, before goose opens one for each migration.
		if _, err := takeSnapshot(ctx, s.db, s.path, state.Version); err != nil {
			return false, fmt.Errorf("snapshot %s before migrating it: %w", s.path, err)
		}
		pruneSnapshots(s.path, keepSnapshots)
	}
	if state.legacy() {
		if err := s.replayLegacySchema(); err != nil {
			return false, fmt.Errorf("bring %s up to the baseline schema: %w", s.path, err)
		}
		if err := stampBaseline(ctx, s.db); err != nil {
			return false, err
		}
	}
	migrator, err := newMigrator(s.db)
	if err != nil {
		return false, err
	}
	if _, err := migrator.Up(ctx); err != nil {
		return false, fmt.Errorf("migrate %s: %w", s.path, err)
	}
	return true, nil
}

func newMigrator(db *sql.DB) (*goose.Provider, error) {
	// The global registry would pick up Go migrations any imported package
	// registered for itself; this store takes only its own.
	return goose.NewProvider(goose.DialectSQLite3, db, migrationSource, goose.WithDisableGlobalRegistry(true))
}

// stampBaseline records a database the legacy step has just brought up to
// date as being at BaselineVersion, without running the baseline over it:
// its tables are already there. The version table and both rows go in one
// transaction, so a crash leaves a database the next Open replays and stamps
// again.
func stampBaseline(ctx context.Context, db *sql.DB) error {
	versions, err := database.NewStore(database.DialectSQLite3, versionTable)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, err := readSchemaState(ctx, tx)
	if err != nil {
		return err
	}
	if !state.Tracked {
		if err := versions.CreateVersionTable(ctx, tx); err != nil {
			return err
		}
		if err := versions.Insert(ctx, tx, database.InsertRequest{Version: 0}); err != nil {
			return err
		}
	}
	if err := versions.Insert(ctx, tx, database.InsertRequest{Version: BaselineVersion}); err != nil {
		return err
	}
	return tx.Commit()
}

// LockPath is the file whose flock serializes changes to the schema of the
// database at dbPath: migrations, rollbacks and down steps.
func LockPath(dbPath string) string {
	return dbPath + ".lock"
}

// lockSchema takes LockPath's flock, waiting up to wait for whoever holds it.
// The kernel drops an flock with its holder, so a process killed mid-migration
// leaves nothing to clean up.
func lockSchema(dbPath string, wait time.Duration) (func(), error) {
	path := LockPath(dbPath)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				file.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			file.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			file.Close()
			return nil, fmt.Errorf("another gate-inbox process has held %s for %s while changing the schema of %s", path, wait, dbPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
