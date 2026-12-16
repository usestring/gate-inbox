package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// legacySchemaCheck is the version check of every build from before #1240,
// as `git show f9339086:internal/store/migrate.go` has it: the applied set is
// goose's version table and nothing else, and a version there above the
// newest the build carries refuses the database. Such a build also applies,
// itself, any version it carries that the table lacks. It reports whether
// the build carrying migrations 1..known would open db without migrating it.
func legacySchemaCheck(t *testing.T, db *sql.DB, known int64) (upToDate bool, err error) {
	t.Helper()
	var applied []int64
	rows, qerr := db.Query(`SELECT DISTINCT version_id FROM ` + versionTable + ` WHERE version_id > 0 ORDER BY version_id`)
	if qerr != nil {
		t.Fatal(qerr)
	}
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		applied = append(applied, version)
	}
	rows.Close()
	var version int64
	if len(applied) > 0 {
		version = applied[len(applied)-1]
	}
	for _, v := range applied {
		if v <= known && v < BaselineVersion {
			return false, &SchemaMismatchError{Missing: v, Applied: true, Version: version, Known: known}
		}
	}
	if version > known {
		return false, &SchemaTooNewError{Version: version, Known: known}
	}
	for v := BaselineVersion; v < version; v++ {
		if !slices.Contains(applied, v) {
			return false, &SchemaMismatchError{Missing: v, Version: version, Known: known}
		}
	}
	return version == known, nil
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func gooseVersions(t *testing.T, db *sql.DB) []int64 {
	t.Helper()
	rows, err := db.Query(`SELECT DISTINCT version_id FROM ` + versionTable + ` WHERE version_id > 0 ORDER BY version_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func compatibleVersionsOf(t *testing.T, db *sql.DB) []int64 {
	t.Helper()
	versions, err := readCompatibleVersions(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

func upTo(n int64) []int64 {
	var out []int64
	for v := BaselineVersion; v <= n; v++ {
		out = append(out, v)
	}
	return out
}

// atHorizon is a database this build migrated, stepped back to
// legacyHorizon: the operator's state.db on 2026-12-16.
func atHorizon(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := MigrateDown(context.Background(), path, legacyHorizon); err != nil {
		t.Fatal(err)
	}
	migrated.Clear()
	return path
}

// A compatible migration past legacyHorizon goes beside goose's table, so a
// build from before #1240 that carries up to the horizon still finds the
// database at a version it knows; a breaking one still lands in goose's
// table, where that build refuses it (2026-12-16: about 35 such MCP servers
// kept the board from applying 00009 at all).
func TestALegacyBuildStillAcceptsTheDatabase(t *testing.T) {
	path := atHorizon(t)
	db := openRaw(t, path)
	if ok, err := legacySchemaCheck(t, db, legacyHorizon); !ok || err != nil {
		t.Fatalf("legacy check before migrating: %v %v", ok, err)
	}
	st, err := Open(path) // the board: AllowMigrations is on in TestMain
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	if got := gooseVersions(t, db); !slices.Equal(got, upTo(legacyHorizon)) {
		t.Fatalf("goose's table holds %v after applying 00009, want it left at %v", got, upTo(legacyHorizon))
	}
	if got := compatibleVersionsOf(t, db); !slices.Contains(got, 9) {
		t.Fatalf("%s holds %v, want 9 in it", compatibleTable, got)
	}
	if ok, err := legacySchemaCheck(t, db, legacyHorizon); !ok || err != nil {
		t.Fatalf("a build carrying up to %d refuses the database after 00009: %v %v", legacyHorizon, ok, err)
	}
	if state := stateAt(t, path); state.Version != KnownVersion() || !slices.Equal(state.Applied, upTo(KnownVersion())) {
		t.Fatalf("this build reads %+v, want every migration up to %d applied", state, KnownVersion())
	}
	// The legacy build reads and writes it as before.
	withMigrationsUpTo(t, legacyHorizon)
	asAnotherProcess(t)
	older, err := Open(path)
	if err != nil {
		t.Fatalf("a build at %d opening the database: %v", legacyHorizon, err)
	}
	if err := older.CreateSession(sample("from-8", "g1")); err != nil {
		t.Fatalf("write from the older build: %v", err)
	}
	older.Close()
}

func TestABreakingMigrationStillLocksOutLegacyBuilds(t *testing.T) {
	path := atHorizon(t)
	withMigrations(t, map[string]string{"09001_breaking.sql": widgets})
	declare(t, map[int64]bool{9001: false})
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	db := openRaw(t, path)
	if got := gooseVersions(t, db); !slices.Equal(got, append(upTo(legacyHorizon), 9001)) {
		t.Fatalf("goose's table holds %v, want 9001 stamped on top of %d", got, legacyHorizon)
	}
	if got := compatibleVersionsOf(t, db); !slices.Equal(got, []int64{9}) {
		t.Fatalf("%s holds %v, want [9]", compatibleTable, got)
	}
	if _, err := legacySchemaCheck(t, db, legacyHorizon); !errors.As(err, new(*SchemaTooNewError)) {
		t.Fatalf("legacy check after a breaking migration: %v, want it refused", err)
	}
	if state := stateAt(t, path); state.Version != 9001 || state.Floor != 9001 || !slices.Equal(state.Applied, append(upTo(9), 9001)) {
		t.Fatalf("state %+v, want 1..9 and 9001 applied, floor 9001", state)
	}
	// Down past both, then up again: each comes off its own table.
	result, err := MigrateDown(context.Background(), path, legacyHorizon)
	if err != nil {
		t.Fatal(err)
	}
	if result.From != 9001 || result.To != legacyHorizon {
		t.Fatalf("down %+v", result)
	}
	if got := gooseVersions(t, db); !slices.Equal(got, upTo(legacyHorizon)) {
		t.Fatalf("goose's table holds %v after stepping down", got)
	}
	if _, ok := schemaOf(t, db)["table "+compatibleTable]; ok {
		t.Fatalf("%s left behind once its last version was stepped down", compatibleTable)
	}
	migrated.Clear()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if state := stateAt(t, path); state.Version != 9001 {
		t.Fatalf("version %d after migrating up again, want 9001", state.Version)
	}
}

// The applied set is goose's table and compatibleTable together, in the
// version check, in what is pending and in the floor; a version stamped in
// goose's table by a build before this one counts the same, and is left
// there.
func TestTheAppliedSetSpansBothTables(t *testing.T) {
	build := Migrations()
	known := KnownVersion()
	for _, tc := range []struct {
		name          string
		goose, beside []int64
	}{
		{"beside goose's table", upTo(legacyHorizon), []int64{9}},
		{"already in goose's table", upTo(9), nil},
		{"in both", upTo(9), []int64{9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			st, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			setVersions(t, st.db, tc.goose...)
			if _, err := st.db.Exec(`DROP TABLE IF EXISTS ` + compatibleTable); err != nil {
				t.Fatal(err)
			}
			for _, v := range tc.beside {
				if _, err := st.db.Exec(`CREATE TABLE IF NOT EXISTS ` + compatibleTable + ` (version_id INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
					t.Fatal(err)
				}
				if _, err := st.db.Exec(`INSERT INTO `+compatibleTable+` VALUES (?, 0)`, v); err != nil {
					t.Fatal(err)
				}
			}
			st.Close()
			state := stateAt(t, path)
			if state.Version != known || !slices.Equal(state.Applied, upTo(known)) {
				t.Fatalf("state %+v, want 1..%d", state, known)
			}
			if done, err := state.upToDate(path, build); !done || err != nil {
				t.Fatalf("upToDate %v %v", done, err)
			}
			if got := pending(state, build); len(got) != 0 {
				t.Fatalf("pending %v, want none", got)
			}
			if got := floorOf(state.Applied); got != BaselineVersion {
				t.Fatalf("floor %d, want the baseline", got)
			}
			status, err := Status(context.Background(), path)
			if err != nil || len(status.Pending) != 0 || status.Version != known {
				t.Fatalf("status %+v %v", status, err)
			}
			migrated.Clear()
			st, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
			db := openRaw(t, path)
			if got := gooseVersions(t, db); !slices.Equal(got, tc.goose) {
				t.Fatalf("Open moved goose's table to %v, want it left at %v", got, tc.goose)
			}
			// One step down takes 9 off wherever it is.
			if _, err := MigrateDown(context.Background(), path, -1); err != nil {
				t.Fatal(err)
			}
			if state := stateAt(t, path); state.Version != legacyHorizon {
				t.Fatalf("version %d after one step down, want %d", state.Version, legacyHorizon)
			}
			if got := gooseVersions(t, db); !slices.Equal(got, upTo(legacyHorizon)) {
				t.Fatalf("goose's table %v after the step down", got)
			}
			if got := compatibleVersionsOf(t, db); len(got) != 0 {
				t.Fatalf("%s %v after the step down", compatibleTable, got)
			}
		})
	}

	t.Run("one pending beside goose's table", func(t *testing.T) {
		path := atHorizon(t)
		state := stateAt(t, path)
		if done, err := state.upToDate(path, build); done || err != nil {
			t.Fatalf("upToDate %v %v, want 9 pending", done, err)
		}
		if got := pending(state, build); !slices.Equal(got, []int64{9}) {
			t.Fatalf("pending %v, want [9]", got)
		}
	})
}

// A rollback to a snapshot taken before 00009 returns the database to
// goose's table alone, and one taken after brings compatibleTable back.
func TestRollbackAcrossACompatibleMigration(t *testing.T) {
	ctx := context.Background()
	path := atHorizon(t)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	snapshots, err := Snapshots(path)
	if err != nil {
		t.Fatal(err)
	}
	var before string
	for _, snap := range snapshots {
		if snap.Version == legacyHorizon {
			before = snap.Name
			break
		}
	}
	if before == "" {
		t.Fatalf("no snapshot at %d among %+v", legacyHorizon, snapshots)
	}
	result, err := Rollback(ctx, path, before)
	if err != nil {
		t.Fatal(err)
	}
	if result.Saved.Version != KnownVersion() {
		t.Fatalf("saved a snapshot at %d, want %d", result.Saved.Version, KnownVersion())
	}
	db := openRaw(t, path)
	if state := stateOf(t, db); state.Version != legacyHorizon {
		t.Fatalf("version %d after rolling back, want %d", state.Version, legacyHorizon)
	}
	if got := compatibleVersionsOf(t, db); len(got) != 0 {
		t.Fatalf("%s holds %v after rolling back before it", compatibleTable, got)
	}
	if _, err := Rollback(ctx, path, result.Saved.Name); err != nil {
		t.Fatal(err)
	}
	if state := stateOf(t, db); state.Version != KnownVersion() {
		t.Fatalf("version %d after rolling forward, want %d", state.Version, KnownVersion())
	}
	if got := compatibleVersionsOf(t, db); !slices.Equal(got, []int64{9}) {
		t.Fatalf("%s holds %v after rolling forward, want [9]", compatibleTable, got)
	}
}

// A build from before compatibility was recorded (Known 0) reads goose's
// table alone, so it holds back only a migration stamped there.
func TestLegacyBuildsHoldOnlyMigrationsStampedInGoosesTable(t *testing.T) {
	path := atHorizon(t)
	holdRegistration(t, path, registration{PID: 999999998, Known: 0, Command: "gate-inbox mcp"})

	t.Run("compatible past the horizon", func(t *testing.T) {
		if err := checkOlderBuilds(path, stateAt(t, path), Migrations()); err != nil {
			t.Fatalf("a compatible migration past the horizon was held: %v", err)
		}
	})
	t.Run("breaking", func(t *testing.T) {
		withMigrations(t, map[string]string{"09001_breaking.sql": widgets})
		declare(t, map[int64]bool{9001: false})
		err := checkOlderBuilds(path, stateAt(t, path), Migrations())
		var live *LiveOlderBuildsError
		if !errors.As(err, &live) || live.Migration != 9001 || len(live.Processes) != 1 {
			t.Fatalf("a breaking migration: %v, want it held for the legacy build", err)
		}
	})
	t.Run("compatible at or below the horizon", func(t *testing.T) {
		older := filepath.Join(t.TempDir(), "state.db")
		copyDB(t, path, older)
		if _, err := MigrateDown(context.Background(), older, legacyHorizon-1); err != nil {
			t.Fatal(err)
		}
		holdRegistration(t, older, registration{PID: 999999997, Known: 0, Command: "gate-inbox mcp"})
		err := checkOlderBuilds(older, stateAt(t, older), Migrations())
		var live *LiveOlderBuildsError
		if !errors.As(err, &live) || live.Migration != 0 {
			t.Fatalf("migration %d with a legacy build live: %v, want it held", legacyHorizon, err)
		}
	})

	// And the board itself applies 00009 with that build live.
	st, err := Open(path)
	if err != nil {
		t.Fatalf("the board's open with a legacy build live: %v", err)
	}
	st.Close()
	if state := stateAt(t, path); state.Version != KnownVersion() {
		t.Fatalf("version %d, want %d", state.Version, KnownVersion())
	}
}

// The board's start never fails on live older builds: it opens the database
// at its schema and applies the migration once they have gone.
func TestTheBoardDefersABlockedMigration(t *testing.T) {
	path := atHorizon(t)
	if _, err := MigrateDown(context.Background(), path, legacyHorizon-1); err != nil {
		t.Fatal(err)
	}
	migrated.Clear()
	release := holdReleasable(t, path, registration{PID: 999999996, Known: 0, Command: "gate-inbox mcp"})

	if _, err := Open(path); !errors.As(err, new(*LiveOlderBuildsError)) {
		t.Fatalf("open without deferral: %v, want it held", err)
	}
	deferBlocked.Store(true)
	t.Cleanup(func() { deferBlocked.Store(false); blockedMigration.Store(nil) })
	migrated.Clear()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("the board's open: %v, want it to start on the current schema", err)
	}
	st.Close()
	blocked := BlockedMigration()
	if blocked == nil || len(blocked.Processes) != 1 || blocked.Processes[0].PID != 999999996 {
		t.Fatalf("BlockedMigration %+v, want the legacy build named", blocked)
	}
	if state := stateAt(t, path); state.Version != legacyHorizon-1 {
		t.Fatalf("version %d while deferred, want it left at %d", state.Version, legacyHorizon-1)
	}
	if still, err := RetryBlockedMigration(path); err != nil || still == nil {
		t.Fatalf("retry with the build still live: %+v %v, want it still blocked", still, err)
	}
	release()
	if still, err := RetryBlockedMigration(path); err != nil || still != nil {
		t.Fatalf("retry once the build has gone: %+v %v, want it applied", still, err)
	}
	if state := stateAt(t, path); state.Version != KnownVersion() {
		t.Fatalf("version %d after the retry, want %d", state.Version, KnownVersion())
	}
}

// holdReleasable is holdRegistration with a release: the process exiting,
// which drops its lock and leaves a stale entry.
func holdReleasable(t *testing.T, dbPath string, reg registration) (release func()) {
	t.Helper()
	dir := procsDir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%d.1", reg.PID)), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(reg)
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { file.Close() }) }
	t.Cleanup(release)
	return release
}

// expandOnly is what the up step of a migration past legacyHorizon may do:
// add a table, an index or a view, add a column that is nullable or has a
// default, and write rows. Anything that drops, renames, retypes or deletes
// takes away something an older build may read or write.
var (
	expandStatement = regexp.MustCompile(`(?is)^(CREATE\s+(TABLE|(UNIQUE\s+)?INDEX|VIEW)\b|INSERT\b|UPDATE\b|ALTER\s+TABLE\s+\S+\s+ADD\s+(COLUMN\s+)?)`)
	notNull         = regexp.MustCompile(`(?i)\bNOT\s+NULL\b`)
	hasDefault      = regexp.MustCompile(`(?i)\bDEFAULT\b`)
	addColumn       = regexp.MustCompile(`(?i)^ALTER\s+TABLE\b`)
	lineComment     = regexp.MustCompile(`--[^\n]*`)
)

// expandOnly is whether one up-step statement only adds. A NOT NULL column
// with no default does not: an older build's inserts, which never name it,
// would fail.
func expandOnly(stmt string) bool {
	if !expandStatement.MatchString(stmt) {
		return false
	}
	return !addColumn.MatchString(stmt) || !notNull.MatchString(stmt) || hasDefault.MatchString(stmt)
}

// upStatements splits a goose file's up step into its statements.
func upStatements(body string) []string {
	up, _, _ := strings.Cut(body, "-- +goose Down")
	_, up, _ = strings.Cut(up, "-- +goose Up")
	up = lineComment.ReplaceAllString(up, "")
	var out []string
	for _, stmt := range strings.Split(up, ";") {
		if stmt = strings.TrimSpace(stmt); stmt != "" {
			out = append(out, stmt)
		}
	}
	return out
}

// allowedBreaking is the migrations past legacyHorizon allowed to be
// breaking, each with why. It is empty, and adding to it is the one way to
// ship a breaking change: such a migration is stamped in goose's table, where
// builds from before #1240 refuse the database, and every older live build
// holds it back. docs/state-db-migrations.md has the expand-and-contract
// pattern that makes one unnecessary.
var allowedBreaking = map[int64]string{}

// Every migration past legacyHorizon is expand-only: declared compatible,
// and, for a SQL file, an up step that only adds.
func TestNewMigrationsAreExpandOnly(t *testing.T) {
	for _, migration := range Migrations() {
		if migration.Version <= legacyHorizon {
			continue
		}
		if _, ok := allowedBreaking[migration.Version]; ok {
			continue
		}
		if !compatibleVersion(migration.Version) {
			t.Errorf("%s is declared breaking. A breaking migration locks out every older build still running; "+
				"change the schema by expand and contract instead (docs/state-db-migrations.md)", migration.Name)
		}
		if !strings.HasSuffix(migration.Name, ".sql") {
			continue
		}
		raw, err := fs.ReadFile(migrationSource, migration.Name)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range upStatements(string(raw)) {
			if !expandOnly(stmt) {
				t.Errorf("%s: %q does not only add to the schema; only new tables, indexes, views, "+
					"nullable or defaulted columns and row writes are allowed (docs/state-db-migrations.md)", migration.Name, firstLine(stmt))
			}
		}
	}
}

func TestExpandOnlyCheckCatchesBreakingStatements(t *testing.T) {
	for stmt, want := range map[string]bool{
		"CREATE TABLE x (id INTEGER)":                                true,
		"CREATE UNIQUE INDEX i ON x(id)":                             true,
		"ALTER TABLE sessions ADD COLUMN a TEXT":                     true,
		"ALTER TABLE sessions ADD COLUMN a TEXT NOT NULL DEFAULT ''": true,
		"INSERT INTO x VALUES (1)":                                   true,
		"DROP TABLE sessions":                                        false,
		"ALTER TABLE sessions DROP COLUMN a":                         false,
		"ALTER TABLE sessions RENAME COLUMN a TO b":                  false,
		"ALTER TABLE sessions RENAME TO s2":                          false,
		"DELETE FROM sessions":                                       false,
		"CREATE TRIGGER t AFTER INSERT ON sessions BEGIN SELECT 1":   false,
	} {
		if got := expandOnly(stmt); got != want {
			t.Errorf("%q: expand-only %v, want %v", stmt, got, want)
		}
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
