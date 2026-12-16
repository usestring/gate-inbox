package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
)

// migrationCompatible says, for every migration this build carries, whether
// an older build that does not know it can still read and write the database
// safely once it is applied. Adding a table, or a column with a default or
// NULL, is: the older build never names it. Moving, renaming, retyping or
// dropping anything an older build reads or writes is not.
//
// A migration missing here counts as not compatible, and
// TestEveryMigrationDeclaresCompatibility fails until it is added. Never
// change an entry for a migration that has shipped: older builds have
// already been told what it is.
var migrationCompatible = map[int64]bool{
	// The baseline: builds from before versioned migrations know no schema
	// version at all.
	1: false,
	2: true, // an index
	3: true, // a new table
	4: true, // new columns, with triggers that keep the settings rows an older build reads in step
	5: true, // a column with a default
	6: true, // a new table
	7: true, // a new table
	8: true, // a column with a default
	9: true, // a new table
}

// compatibleVersion reports whether the migration at version is declared
// safe for older builds.
func compatibleVersion(version int64) bool {
	return migrationCompatible[version]
}

// floorOf is the minimum compatible build of a database with versions
// applied: the newest migration among them an older build cannot work beside,
// which a build must carry to write to it. It is never below the baseline.
func floorOf(versions []int64) int64 {
	floor := BaselineVersion
	for _, version := range versions {
		if !compatibleVersion(version) {
			floor = max(floor, version)
		}
	}
	return floor
}

// writeFloor records the database's minimum compatible build. It lives in
// SQLite's user_version header field, which nothing else here uses and which
// every older build ignores, so recording it changes no schema an older
// build compares against. Snapshots and rollbacks carry it with the pages.
func writeFloor(ctx context.Context, db *sql.DB, floor int64) error {
	_, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", floor))
	return err
}

// migrationsAllowed is whether this process may bring an existing database
// forward. Only the board and `gate-inbox db up` turn it on; see
// AllowMigrations.
var migrationsAllowed atomic.Bool

// breakingAllowed is whether this process may apply a migration that is not
// compatible while processes from older builds still use the database; see
// AllowBreakingMigrations.
var breakingAllowed atomic.Bool

// AllowMigrations lets this process migrate an existing state.db forward.
// Only the board's start and `gate-inbox db up` call it. Every other
// process -- a session's MCP server, a hook, `spawn`, `kill`, any CLI verb,
// a development build run from a temp dir -- leaves an older database
// exactly as it found it and refuses with SchemaBehindError: on 2026-12-16 a
// dev build's `spawn`, run without GATE_INBOX_HOME, migrated the live
// state.db forward and the installed board and `gi` could no longer start.
// A database with no tables yet is still built by whoever opens it first.
func AllowMigrations() { migrationsAllowed.Store(true) }

// AllowBreakingMigrations lets this process apply a migration that older
// builds cannot work beside even while some of them are live; it also turns
// on AllowMigrations. It is the operator's explicit override of
// LiveOlderBuildsError.
func AllowBreakingMigrations() {
	AllowMigrations()
	breakingAllowed.Store(true)
}

// deferBlocked is whether a migration refused for live older builds leaves
// the database as it is and lets Open go on; see DeferBlockedMigrations.
var deferBlocked atomic.Bool

// blockedMigration is the refusal a deferred migration last met, nil once
// nothing is waiting.
var blockedMigration atomic.Pointer[LiveOlderBuildsError]

// DeferBlockedMigrations makes a migration that LiveOlderBuildsError would
// refuse wait instead of failing Open: the database stays at its schema, Open
// returns it, and BlockedMigration says what the migration waits on. Only the
// board's start calls it. A board that exited on the refusal left the operator
// with no board until every older session was restarted by hand; one that
// starts runs on the current schema, and RetryBlockedMigration applies the
// migration once those processes have gone. Only a migration stamped in
// goose's version table can be refused at all (see checkOlderBuilds), and
// TestNewMigrationsAreExpandOnly keeps new ones out of it.
func DeferBlockedMigrations() { deferBlocked.Store(true) }

// BlockedMigration is the refusal the last deferred migration met: which
// migration and which live processes it waits on. nil is nothing waiting.
func BlockedMigration() *LiveOlderBuildsError { return blockedMigration.Load() }

// RetryBlockedMigration opens the database at path again, checking its
// version afresh, which applies a deferred migration once nothing blocks it.
// It returns what still blocks it, nil once it is applied.
func RetryBlockedMigration(path string) (*LiveOlderBuildsError, error) {
	forgetMigrated(path)
	st, err := Open(path)
	if err != nil {
		return BlockedMigration(), err
	}
	defer st.Close()
	// Another process (`db up`) may have applied it meanwhile.
	if state, err := readSchemaState(context.Background(), st.db); err == nil {
		if done, err := state.upToDate(path, Migrations()); done && err == nil {
			blockedMigration.Store(nil)
		}
	}
	return BlockedMigration(), nil
}

// SchemaBehindError is an existing database older than this build, opened by
// a process that may not migrate it. Nothing was changed.
type SchemaBehindError struct {
	Path    string
	Version int64 // the database's; 0 for one from before versioned migrations
	Known   int64 // this build's newest
}

func (e *SchemaBehindError) Error() string {
	return fmt.Sprintf("%s is at schema version %d, older than this gate-inbox build (%d). "+
		"Only the board, or `gate-inbox db up`, migrates it, so this command left it as it was. "+
		"Start the board from this build or run `gate-inbox db up`, then try again. "+
		"A development build must run with GATE_INBOX_HOME set to a scratch directory, never against the live one",
		e.Path, e.Version, e.Known)
}

// LiveOlderBuildsError is a migration refused because processes from builds
// it would break still use the database.
type LiveOlderBuildsError struct {
	Path string
	// Migration is the newest pending migration that is not compatible, or
	// 0 when every pending one is and only builds from before compatibility
	// was recorded are in the way: a pending migration at or below
	// legacyHorizon goes in goose's version table, where they refuse any
	// version newer than their own.
	Migration int64
	Processes []LiveProcess
}

func (e *LiveOlderBuildsError) Error() string {
	var b strings.Builder
	if e.Migration > 0 {
		fmt.Fprintf(&b, "migration %d of %s is not compatible with older gate-inbox builds, and %d process(es) from builds it would break still use it:",
			e.Migration, e.Path, len(e.Processes))
	} else {
		fmt.Fprintf(&b, "migrating %s would break %d process(es) still using it from builds from before schema compatibility was recorded, which refuse a newer version in goose's version table:",
			e.Path, len(e.Processes))
	}
	for _, proc := range e.Processes {
		b.WriteString("\n  " + proc.String())
	}
	b.WriteString("\nThey would fail on every call once it is applied. Quit them first (restart those sessions or reconnect their " +
		"gate-inbox MCP server), or migrate anyway with `gate-inbox db up --allow-breaking-migration` " +
		"or by starting the board with `gate-inbox --allow-breaking-migration`")
	return b.String()
}

// pending is every migration of build the database has not applied.
func pending(state schemaState, build []Migration) []int64 {
	applied := make(map[int64]bool, len(state.Applied))
	for _, version := range state.Applied {
		applied[version] = true
	}
	var out []int64
	for _, migration := range build {
		if !applied[migration.Version] {
			out = append(out, migration.Version)
		}
	}
	return out
}

// checkOlderBuilds refuses to migrate while a process from a build the
// migrations would break still uses the database. A build that registered
// (Known > 0) reads the floor and compatibleTable, so only a pending
// migration that is not compatible and that it does not carry breaks it. A
// build from before that (Known 0) reads goose's version table alone and
// refuses any version there newer than its own, so only a pending migration
// stamped in that table breaks it; a compatible one past legacyHorizon goes
// in compatibleTable, which it never reads (2026-12-16: about 35 such MCP
// servers, which nothing restarts, held every migration back).
func checkOlderBuilds(path string, state schemaState, build []Migration) error {
	versions := pending(state, build)
	if len(versions) == 0 || breakingAllowed.Load() {
		return nil
	}
	var breaking int64
	stamped := false
	for _, version := range versions {
		if !compatibleVersion(version) {
			breaking = max(breaking, version)
		}
		stamped = stamped || stampedInVersionTable(version)
	}
	if !stamped {
		return nil
	}
	var older []LiveProcess
	for _, proc := range LiveProcesses(path) {
		if proc.Known == 0 || proc.Known < breaking {
			older = append(older, proc)
		}
	}
	if len(older) == 0 {
		return nil
	}
	return &LiveOlderBuildsError{Path: path, Migration: breaking, Processes: older}
}
