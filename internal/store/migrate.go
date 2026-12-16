package store

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

// goMigration is a migration written in Go, for a change SQL cannot express.
// Name is the file it lives in, numbered like a SQL file; Up and Down each
// run in their own transaction.
type goMigration struct {
	Name     string
	Up, Down func(context.Context, *sql.Tx) error
}

// goMigrations is every Go migration this build carries. Each one appends
// itself from its file's init. newMigrator hands this list to goose and
// Migrations reads it, so KnownVersion counts every version goose applies.
var goMigrations []goMigration

// Migration names one migration file.
type Migration struct {
	Version int64  `json:"version"`
	Name    string `json:"name"`
}

// Migrations lists this build's migrations, SQL and Go, oldest first.
func Migrations() []Migration {
	var out []Migration
	entries, _ := fs.ReadDir(migrationSource, ".")
	for _, entry := range entries {
		if version, err := goose.NumericComponent(entry.Name()); err == nil {
			out = append(out, Migration{Version: version, Name: entry.Name()})
		}
	}
	for _, migration := range goMigrations {
		if version, err := goose.NumericComponent(migration.Name); err == nil {
			out = append(out, Migration{Version: version, Name: migration.Name})
		}
	}
	slices.SortFunc(out, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	return out
}

// KnownVersion is the newest migration this build carries: the version it
// brings every database it opens to, and the newest it will write to.
func KnownVersion() int64 {
	var known int64
	for _, migration := range Migrations() {
		known = max(known, migration.Version)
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

// SchemaMismatchError is a database whose applied migrations this build's
// set does not line up with: it has one applied that this build does not
// carry, which a build from another branch wrote, or this build carries one
// older than the database's newest that the database never applied. Either
// way the two disagree about what the schema is, so Open refuses.
type SchemaMismatchError struct {
	Path string
	// Missing is the migration one side has and the other lacks.
	Missing int64
	// Applied is whether the database has Missing applied (and this build
	// lacks it), rather than this build carrying it unapplied.
	Applied bool
	Version int64 // the database's newest
	Known   int64 // this build's newest
}

func (e *SchemaMismatchError) Error() string {
	if e.Applied {
		return fmt.Sprintf("%s has migration %d applied, which this gate-inbox build (migrations up to %d) does not carry; "+
			"the database is at version %d from a build with a different set, so this one will not write to it. "+
			"Run that build again, or restore a snapshot taken before migration %d with `gate-inbox db rollback <snapshot>` "+
			"(`gate-inbox db backups` lists them)", e.Path, e.Missing, e.Known, e.Version, e.Missing)
	}
	return fmt.Sprintf("%s is at schema version %d but never applied migration %d, which this gate-inbox build carries "+
		"and which comes before it; a build with a different set migrated it, so this one will not apply %d out of order. "+
		"Run that build again, or restore a snapshot taken before version %d with `gate-inbox db rollback <snapshot>` "+
		"(`gate-inbox db backups` lists them)", e.Path, e.Version, e.Missing, e.Missing, e.Version)
}

// schemaState is what a database records about its own migrations.
type schemaState struct {
	// Version is the newest migration applied, 0 for a database goose has
	// never stamped.
	Version int64
	// Applied is every migration applied, oldest first: those in goose's
	// version table and those in compatibleTable together.
	Applied []int64
	// Tracked is whether goose's version table exists.
	Tracked bool
	// Empty is a database with no tables of its own: a file just created.
	Empty bool
	// Floor is the database's minimum compatible build: the newest
	// migration applied that older builds cannot work beside, so the oldest
	// version a build must know to write to it. 0 is a database no build
	// that records it has migrated, which a build older than its schema must
	// not write to. See compat.go.
	Floor int64
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readSchemaState(ctx context.Context, q querier) (schemaState, error) {
	var tables, tracked, side int
	err := q.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE name = ?), count(*) FILTER (WHERE name = ?)
		FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`, versionTable, compatibleTable).Scan(&tables, &tracked, &side)
	if err != nil {
		return schemaState{}, err
	}
	state := schemaState{Tracked: tracked > 0, Empty: tables == tracked+side}
	if err := q.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&state.Floor); err != nil {
		return schemaState{}, err
	}
	if !state.Tracked {
		return state, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT version_id FROM `+versionTable+` WHERE version_id > 0 ORDER BY version_id`)
	if err != nil {
		return schemaState{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return schemaState{}, err
		}
		state.Applied = append(state.Applied, version)
	}
	if err := rows.Err(); err != nil {
		return schemaState{}, err
	}
	rows.Close()
	// The compatible migrations past legacyHorizon are recorded beside
	// goose's table, where builds from before #1240 do not look; see
	// sidetable.go. A database whose goose table already holds one keeps it
	// there, and a version in both counts once.
	compatible, err := readCompatibleVersions(ctx, q)
	if err != nil {
		return schemaState{}, err
	}
	for _, version := range compatible {
		if !slices.Contains(state.Applied, version) {
			state.Applied = append(state.Applied, version)
		}
	}
	slices.Sort(state.Applied)
	if n := len(state.Applied); n > 0 {
		state.Version = state.Applied[n-1]
	}
	return state, nil
}

// upToDate reports whether the database needs no migration, and refuses one
// this build cannot safely write: newer than it knows, unless every migration
// past what it knows is compatible (the database's Floor is one it carries),
// or with a set of applied migrations that does not line up with the build's.
func (state schemaState) upToDate(path string, build []Migration) (bool, error) {
	var known int64
	carried := make(map[int64]bool, len(build))
	for _, migration := range build {
		known = max(known, migration.Version)
		carried[migration.Version] = true
	}
	applied := make(map[int64]bool, len(state.Applied))
	for _, version := range state.Applied {
		applied[version] = true
		if !carried[version] && version <= known {
			return false, &SchemaMismatchError{Path: path, Missing: version, Applied: true, Version: state.Version, Known: known}
		}
	}
	for _, migration := range build {
		if migration.Version < state.Version && !applied[migration.Version] {
			return false, &SchemaMismatchError{Path: path, Missing: migration.Version, Version: state.Version, Known: known}
		}
	}
	if state.Version > known {
		if state.newerButCompatible(known) {
			return true, nil
		}
		return false, &SchemaTooNewError{Path: path, Version: state.Version, Known: known}
	}
	return state.Tracked && state.Version == known, nil
}

// newerButCompatible is a database past known whose every migration beyond
// it a newer build declared compatible, so a build knowing up to known can go
// on reading and writing it.
func (state schemaState) newerButCompatible(known int64) bool {
	return state.Version > known && state.Floor > 0 && state.Floor <= known
}

// legacy is a database an older build wrote, before goose stamped it.
func (state schemaState) legacy() bool {
	return !state.Empty && state.Version < BaselineVersion
}

// migrate brings the database to KnownVersion, or refuses one past it. It
// reports whether this call did the work. A database it may not bring
// forward, whose pending migrations may all wait (runsBehind), it leaves
// where it is and opens as it is: always for a process that may not migrate,
// and, with deferHeld, for the board when live older builds hold the
// migration, recording the refusal in deferred.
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
func (s *Store) migrate(ctx context.Context, deferHeld bool) (bool, error) {
	build := Migrations()
	state, err := readSchemaState(ctx, s.db)
	if err != nil {
		return false, err
	}
	if done, err := state.upToDate(s.path, build); done || err != nil {
		if done && err == nil && migrationsAllowed.Load() && state.Version == KnownVersion() && state.Floor == 0 {
			// Up to date, but migrated by a build from before the floor
			// was recorded: record it, so older builds that read it can
			// tell whether to go on.
			return false, writeFloor(ctx, s.db, floorOf(state.Applied))
		}
		return false, err
	}
	if !state.Empty && !migrationsAllowed.Load() {
		if runsBehind(state, build) {
			return false, nil
		}
		return false, &SchemaBehindError{Path: s.path, Version: state.Version, Known: KnownVersion()}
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
	if done, err := state.upToDate(s.path, build); done || err != nil {
		if done {
			s.clearDeferred()
		}
		return false, err
	}
	if !state.Empty {
		if err := checkOlderBuilds(s.path, state, build); err != nil {
			var held *LiveOlderBuildsError
			if deferHeld && errors.As(err, &held) && runsBehind(state, build) {
				if abs, absErr := filepath.Abs(s.path); absErr == nil {
					deferred.Store(abs, held)
				}
				return false, nil
			}
			return false, err
		}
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
	// The floor goes up before the migrations run, so an older build that
	// reads it while they do stops before a breaking one lands, and is set
	// exactly once they are done.
	all := make([]int64, 0, len(build))
	for _, migration := range build {
		all = append(all, migration.Version)
	}
	if err := writeFloor(ctx, s.db, max(state.Floor, floorOf(all))); err != nil {
		return false, fmt.Errorf("record the minimum compatible build of %s: %w", s.path, err)
	}
	migrator, err := newMigrator(s.db)
	if err != nil {
		return false, err
	}
	if _, err := migrator.Up(ctx); err != nil {
		return false, fmt.Errorf("migrate %s: %w", s.path, err)
	}
	if err := recordFloor(ctx, s.db); err != nil {
		return false, fmt.Errorf("record the minimum compatible build of %s: %w", s.path, err)
	}
	s.clearDeferred()
	return true, nil
}

func (s *Store) clearDeferred() {
	if abs, err := filepath.Abs(s.path); err == nil {
		deferred.Delete(abs)
	}
}

// MigrateNow brings the database at path to this build's schema, as the
// board's start does, but never leaves it behind: live older builds that
// hold the migration are a LiveOlderBuildsError. `gate-inbox db up` and
// MigrateWhenClear use it. The caller must have called AllowMigrations.
func MigrateNow(path string) error {
	st, err := connect(path)
	if err != nil {
		return err
	}
	defer st.Close()
	_, err = st.migrate(context.Background(), false)
	return err
}

// MigrateWhenClear tries MigrateNow every interval until it applies the
// migrations (nil) or ctx ends. The board runs it after an open that left
// the database behind (DeferredMigration), so the migration lands on its own
// once the last older MCP server exits, without a restart. Live older builds
// are the expected wait; any other failure, such as the schema lock held past
// its wait, goes to report and is tried again too, because giving up would
// leave the board behind until it restarts.
func MigrateWhenClear(ctx context.Context, path string, interval time.Duration, report func(error)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		err := MigrateNow(path)
		if err == nil {
			return nil
		}
		if !errors.As(err, new(*LiveOlderBuildsError)) && report != nil {
			report(err)
		}
	}
}

// recordFloor sets the database's minimum compatible build from the
// migrations it has applied.
func recordFloor(ctx context.Context, db *sql.DB) error {
	state, err := readSchemaState(ctx, db)
	if err != nil {
		return err
	}
	return writeFloor(ctx, db, floorOf(state.Applied))
}

func newMigrator(db *sql.DB) (*goose.Provider, error) {
	registered := make([]*goose.Migration, 0, len(goMigrations))
	for _, migration := range goMigrations {
		version, err := goose.NumericComponent(migration.Name)
		if err != nil {
			return nil, fmt.Errorf("go migration %s: %w", migration.Name, err)
		}
		registered = append(registered, goose.NewGoMigration(version,
			&goose.GoFunc{RunTx: migration.Up}, &goose.GoFunc{RunTx: migration.Down}))
	}
	// The global registry would pick up Go migrations any imported package
	// registered for itself; this store takes only its own.
	// The split store records a compatible migration past legacyHorizon
	// outside goose's own table; see sidetable.go.
	versions, err := newSplitStore()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectCustom, db, migrationSource, goose.WithStore(versions),
		goose.WithDisableGlobalRegistry(true), goose.WithGoMigrations(registered...))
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

// lockPath is the file whose flock serializes changes to the schema of the
// database at dbPath: migrations, rollbacks and down steps.
func lockPath(dbPath string) string {
	return dbPath + ".lock"
}

// lockSchema takes lockPath's flock, waiting up to wait for whoever holds it.
// The kernel drops an flock with its holder, so a process killed mid-migration
// leaves nothing to clean up.
func lockSchema(dbPath string, wait time.Duration) (func(), error) {
	path := lockPath(dbPath)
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
