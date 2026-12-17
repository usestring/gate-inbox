package store

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// openHelperEnv makes the test binary, started by TestConcurrentOpensMigrateOnce,
// open the database it names and report instead of running tests.
const openHelperEnv = "GATE_INBOX_STORE_OPEN_HELPER"

// openHelper is one of the processes racing to open a database: it says it
// has started, migrates, and prints whether it did the work and the version
// it found afterwards.
func openHelper(path string) int {
	fmt.Println("started")
	st, err := connect(path)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	defer st.Close()
	did, err := st.migrate(context.Background(), true)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	state, err := readSchemaState(context.Background(), st.db)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	fmt.Printf("migrated=%v version=%d\n", did, state.Version)
	return 0
}

// withMigrations makes Open apply this build's migrations plus extra, named
// by file, for the rest of the test. Tests number theirs from 9001 so they
// never collide with a real one.
func withMigrations(t *testing.T, extra map[string]string) {
	t.Helper()
	source := fstest.MapFS{}
	real := migrationSource
	entries, err := fs.ReadDir(real, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := fs.ReadFile(real, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		source[entry.Name()] = &fstest.MapFile{Data: data}
	}
	for name, body := range extra {
		source[name] = &fstest.MapFile{Data: []byte(body)}
	}
	migrationSource = source
	migrated.Clear()
	t.Cleanup(func() {
		migrationSource = real
		migrated.Clear()
	})
}

// widgets is a migration past the baseline of the kinds later ones will be:
// a new table and a new column, each undone by its down step.
const widgets = `-- +goose Up
CREATE TABLE test_widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
ALTER TABLE sessions ADD COLUMN test_flag INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE sessions DROP COLUMN test_flag;
DROP TABLE test_widgets;
`

// withGoMigrations adds Go migrations to the build's for the rest of the
// test, numbered from 9001 like withMigrations' files.
func withGoMigrations(t *testing.T, extra ...goMigration) {
	t.Helper()
	real := goMigrations
	goMigrations = append(slices.Clone(real), extra...)
	migrated.Clear()
	t.Cleanup(func() {
		goMigrations = real
		migrated.Clear()
	})
}

// settingCopies is a Go migration of the kind SQL alone cannot do: it reads
// rows, transforms each in Go, and writes them to a new table. Its down step
// drops only the copy, so the source rows survive a round trip.
var settingCopies = goMigration{
	Name: "09002_test_setting_copies.go",
	Up: func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE test_setting_copies (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT key, value FROM settings`)
		if err != nil {
			return err
		}
		copies := map[string]string{}
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				rows.Close()
				return err
			}
			copies[key] = strings.ToUpper(value)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for key, value := range copies {
			if _, err := tx.ExecContext(ctx, `INSERT INTO test_setting_copies (key, value) VALUES (?, ?)`, key, value); err != nil {
				return err
			}
		}
		return nil
	},
	Down: func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TABLE test_setting_copies`)
		return err
	},
}

var sqlSpace = regexp.MustCompile(`\s+`)

// schemaOf is every object in the database with the text that created it,
// keyed "type name". The text is compared with its whitespace taken out,
// because a column an ALTER added is stored as ", col ..." after the last
// one where a CREATE written out in full has it on a line of its own. Tables
// SQLite keeps for itself, and indexes it makes for a key, carry no text.
func schemaOf(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT type, name, sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	schema := map[string]string{}
	for rows.Next() {
		var kind, name, text string
		if err := rows.Scan(&kind, &name, &text); err != nil {
			t.Fatal(err)
		}
		schema[kind+" "+name] = sqlSpace.ReplaceAllString(text, "")
	}
	return schema
}

// columnsOf is PRAGMA table_info for every table, one line per column.
func columnsOf(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	columns := map[string][]string{}
	for object := range schemaOf(t, db) {
		table, ok := strings.CutPrefix(object, "table ")
		if !ok {
			continue
		}
		rows, err := db.Query(`SELECT cid, name, type, "notnull", COALESCE(dflt_value, 'NULL'), pk FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var cid, notNull, pk int
			var name, kind, dflt string
			if err := rows.Scan(&cid, &name, &kind, &notNull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			columns[table] = append(columns[table], fmt.Sprintf("%d %s %s notnull=%d default=%s pk=%d", cid, name, kind, notNull, dflt, pk))
		}
		rows.Close()
	}
	return columns
}

func settingsOf(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	settings := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		settings[key] = value
	}
	return settings
}

func stateOf(t *testing.T, db *sql.DB) schemaState {
	t.Helper()
	state, err := readSchemaState(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func migrationVersions() []int64 {
	var versions []int64
	for _, migration := range Migrations() {
		versions = append(versions, migration.Version)
	}
	return versions
}

// legacyDatabase writes a database from one of testdata/legacy's fixtures,
// as the build that wrote it left it.
func legacyDatabase(t *testing.T, fixture string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "legacy", fixture))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := connect(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(string(data)); err != nil {
		t.Fatalf("load %s: %v", fixture, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	migrated.Clear()
	return path
}

func legacyFixtures(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join("testdata", "legacy", "*.sql"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no legacy fixtures: %v", err)
	}
	var names []string
	for _, match := range matches {
		names = append(names, filepath.Base(match))
	}
	return names
}

func TestEveryMigrationFileIsNumbered(t *testing.T) {
	entries, err := fs.ReadDir(migrationSource, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, err := goose.NumericComponent(entry.Name()); err != nil {
			t.Errorf("%s: %v", entry.Name(), err)
		}
	}
	for _, migration := range goMigrations {
		if _, err := goose.NumericComponent(migration.Name); err != nil {
			t.Errorf("%s: %v", migration.Name, err)
		}
		if _, err := os.Stat(migration.Name); err != nil {
			t.Errorf("go migration %s is not named for its file: %v", migration.Name, err)
		}
		if migration.Up == nil || migration.Down == nil {
			t.Errorf("go migration %s needs both an up and a down step", migration.Name)
		}
	}
	if _, err := newMigrator(newTestStore(t).db); err != nil {
		t.Fatalf("goose refuses this build's migrations: %v", err)
	}
	if KnownVersion() < BaselineVersion {
		t.Fatalf("KnownVersion = %d, below the baseline", KnownVersion())
	}
}

// A new database is built by the migrations alone, stamped with every one,
// and has nothing to snapshot.
func TestFreshDatabaseIsBuiltByMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	state := stateOf(t, st.db)
	if !state.Tracked || state.Version != KnownVersion() || !slices.Equal(state.Applied, migrationVersions()) {
		t.Fatalf("fresh database state %+v, want every migration %v applied", state, migrationVersions())
	}
	if _, err := os.Stat(SnapshotDir(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a fresh database was snapshotted: %v", err)
	}
	if got := settingsOf(t, st.db)[nameSourceBackfill]; got != "1" {
		t.Fatalf("name_source_backfill = %q, want the one-time pass marked done", got)
	}
}

// The baseline migration and the legacy step build the same database: every
// table, column, index and setting, down to the text each was created with.
func TestBaselineMatchesTheLegacySchema(t *testing.T) {
	ctx := context.Background()
	legacy, err := connect(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if err := legacy.replayLegacySchema(); err != nil {
		t.Fatal(err)
	}
	if err := stampBaseline(ctx, legacy.db); err != nil {
		t.Fatal(err)
	}

	fresh, err := connect(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	migrator, err := newMigrator(fresh.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, BaselineVersion); err != nil {
		t.Fatal(err)
	}

	if got, want := schemaOf(t, fresh.db), schemaOf(t, legacy.db); !maps.Equal(got, want) {
		for object := range maps.Keys(want) {
			if got[object] != want[object] {
				t.Errorf("%s:\n baseline %s\n legacy   %s", object, got[object], want[object])
			}
		}
		for object := range maps.Keys(got) {
			if _, ok := want[object]; !ok {
				t.Errorf("%s: only the baseline creates it", object)
			}
		}
	}
	if got, want := columnsOf(t, fresh.db), columnsOf(t, legacy.db); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("columns differ:\n baseline %v\n legacy   %v", got, want)
	}
	if got, want := settingsOf(t, fresh.db), settingsOf(t, legacy.db); !maps.Equal(got, want) {
		t.Errorf("settings: baseline %v, legacy %v", got, want)
	}
	if got, want := stateOf(t, fresh.db), stateOf(t, legacy.db); !slices.Equal(got.Applied, want.Applied) {
		t.Errorf("applied: baseline %v, legacy stamp %v", got.Applied, want.Applied)
	}
}

// A database written by an older build opens on this one with every row it
// had, in the shape a new database has, after a snapshot of how it was.
// Tables an older build made that this one no longer does are kept.
func TestOpenUpgradesOlderDatabases(t *testing.T) {
	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	fresh, err := Open(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	wantSchema, wantColumns := schemaOf(t, fresh.db), columnsOf(t, fresh.db)
	fresh.Close()

	for _, fixture := range legacyFixtures(t) {
		t.Run(fixture, func(t *testing.T) {
			path := legacyDatabase(t, fixture)
			st, err := Open(path)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer st.Close()

			if state := stateOf(t, st.db); state.Version != KnownVersion() {
				t.Fatalf("version %d after open, want %d", state.Version, KnownVersion())
			}
			gotSchema, gotColumns := schemaOf(t, st.db), columnsOf(t, st.db)
			for object, text := range wantSchema {
				if kind, _, _ := strings.Cut(object, " "); kind == "index" && gotSchema[object] != text {
					t.Errorf("%s: %q, want %q", object, gotSchema[object], text)
				}
			}
			for table, columns := range wantColumns {
				// An upgraded table holds its columns in the order they were
				// added, so each is matched by name, type, default and key.
				got := map[string]string{}
				for _, column := range gotColumns[table] {
					_, rest, _ := strings.Cut(column, " ")
					name, _, _ := strings.Cut(rest, " ")
					got[name] = rest
				}
				for _, column := range columns {
					_, rest, _ := strings.Cut(column, " ")
					name, _, _ := strings.Cut(rest, " ")
					if got[name] != rest {
						t.Errorf("%s.%s: %q, want %q", table, name, got[name], rest)
					}
				}
			}

			for _, id := range []string{"s-old-1", "s-old-2"} {
				if _, err := st.Get(id); err != nil {
					t.Errorf("session %s did not survive the upgrade: %v", id, err)
				}
			}
			if got := settingsOf(t, st.db)["fixture/kept"]; got != "yes" {
				t.Errorf("setting fixture/kept = %q after the upgrade", got)
			}
			for object := range schemaOf(t, st.db) {
				if _, ok := wantSchema[object]; !ok && strings.HasPrefix(object, "table ") {
					t.Logf("kept a table this build no longer creates: %s", object)
				}
			}

			snapshots, err := Snapshots(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshots) != 1 || snapshots[0].Version != 0 {
				t.Fatalf("snapshots %+v, want one taken at version 0", snapshots)
			}
			copyOf, err := sql.Open("sqlite", readOnlyDSN(snapshots[0].Path))
			if err != nil {
				t.Fatal(err)
			}
			defer copyOf.Close()
			if state := stateOf(t, copyOf); state.Tracked || state.Empty {
				t.Fatalf("the snapshot is not the database as the older build left it: %+v", state)
			}

			migrated.Clear()
			again, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			again.Close()
			if snapshots, _ := Snapshots(path); len(snapshots) != 1 {
				t.Fatalf("an Open with nothing pending took a snapshot: %d now", len(snapshots))
			}
		})
	}
}

// Two processes opening the same old database at once: one migrates, the
// other waits on the lock and then finds nothing left to do.
func TestConcurrentOpensMigrateOnce(t *testing.T) {
	path := legacyDatabase(t, legacyFixtures(t)[0])
	// Hold the lock so both processes are waiting on it when it is released,
	// rather than one finishing before the other starts.
	unlock, err := lockSchema(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	type helper struct {
		cmd    *exec.Cmd
		out    *bufio.Scanner
		result string
		done   chan error
	}
	var helpers []*helper
	for range 2 {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(tmuxtest.Environ(), openHelperEnv+"="+path)
		cmd.Stderr = os.Stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		h := &helper{cmd: cmd, out: bufio.NewScanner(stdout), done: make(chan error, 1)}
		if !h.out.Scan() || h.out.Text() != "started" {
			t.Fatalf("helper did not start: %q", h.out.Text())
		}
		helpers = append(helpers, h)
	}
	for _, h := range helpers {
		go func() {
			var lines []string
			for h.out.Scan() {
				lines = append(lines, h.out.Text())
			}
			h.result = strings.Join(lines, "\n")
			h.done <- h.cmd.Wait()
		}()
	}
	time.Sleep(300 * time.Millisecond)
	for _, h := range helpers {
		select {
		case err := <-h.done:
			t.Fatalf("a helper finished while another process held the lock: %v", err)
		default:
		}
	}
	unlock()
	for _, h := range helpers {
		select {
		case err := <-h.done:
			if err != nil {
				t.Fatalf("helper: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("a helper never finished")
		}
	}
	want := fmt.Sprintf("version=%d", KnownVersion())
	var did int
	var results []string
	for _, h := range helpers {
		result := h.result
		results = append(results, result)
		if !strings.HasSuffix(result, want) {
			t.Fatalf("helper reported %q, want it to see %s", result, want)
		}
		if strings.Contains(result, "migrated=true") {
			did++
		}
	}
	if did != 1 {
		t.Fatalf("%d processes migrated, want exactly one: %q", did, results)
	}
	if snapshots, _ := Snapshots(path); len(snapshots) != 1 {
		t.Fatalf("%d snapshots, want the migrating process's one", len(snapshots))
	}
}

// Every migration's down step undoes its up step exactly, and its up step
// can then run again: the database's schema after each step is compared,
// migration by migration, including one past the baseline of the shape later
// migrations take, SQL and Go.
func TestEveryMigrationRoundTrips(t *testing.T) {
	withMigrations(t, map[string]string{"09001_test_widgets.sql": widgets})
	withGoMigrations(t, settingCopies)
	ctx := context.Background()
	st, err := connect(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	migrator, err := newMigrator(st.db)
	if err != nil {
		t.Fatal(err)
	}
	// goose makes its version table on first use; the round trips are
	// measured from there.
	if _, err := migrator.GetDBVersion(ctx); err != nil {
		t.Fatal(err)
	}
	for _, migration := range Migrations() {
		before := schemaOf(t, st.db)
		if _, err := migrator.UpByOne(ctx); err != nil {
			t.Fatalf("up %s: %v", migration.Name, err)
		}
		after := schemaOf(t, st.db)
		if maps.Equal(before, after) {
			t.Fatalf("up %s changed nothing", migration.Name)
		}
		if _, err := migrator.Down(ctx); err != nil {
			t.Fatalf("down %s: %v", migration.Name, err)
		}
		if got := schemaOf(t, st.db); !maps.Equal(got, before) {
			t.Fatalf("down %s left %v, want %v", migration.Name, got, before)
		}
		if _, err := migrator.UpByOne(ctx); err != nil {
			t.Fatalf("up %s again: %v", migration.Name, err)
		}
		if got := schemaOf(t, st.db); !maps.Equal(got, after) {
			t.Fatalf("up %s again left a different schema", migration.Name)
		}
	}
	if state := stateOf(t, st.db); state.Version != 9002 {
		t.Fatalf("version %d after every step, want 9002", state.Version)
	}
}

// A Go migration counts toward the build's version exactly as a SQL file
// does: Open applies it to an existing database, reopening does not mistake
// the database for a newer build's, and status lists it while pending.
func TestGoMigrationsAreAppliedAndKnown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("fixture", "kept"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	withGoMigrations(t, settingCopies)
	if got := Migrations(); got[len(got)-1] != (Migration{Version: 9002, Name: settingCopies.Name}) {
		t.Fatalf("Migrations() ends with %v, want the Go migration", got[len(got)-1])
	}
	if KnownVersion() != 9002 {
		t.Fatalf("KnownVersion = %d, want 9002", KnownVersion())
	}
	status, err := Status(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Pending) != 1 || status.Pending[0].Name != settingCopies.Name {
		t.Fatalf("pending %v, want only the Go migration", status.Pending)
	}

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var copied string
	if err := st.db.QueryRow(`SELECT value FROM test_setting_copies WHERE key = 'fixture'`).Scan(&copied); err != nil {
		t.Fatal(err)
	}
	if copied != "KEPT" {
		t.Fatalf("copied %q, want KEPT", copied)
	}
	if got := settingsOf(t, st.db)["fixture"]; got != "kept" {
		t.Fatalf("source setting %q after the move, want kept", got)
	}
	st.Close()

	migrated.Clear()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("reopen after a Go migration: %v", err)
	}
	defer st.Close()
	if state := stateOf(t, st.db); state.Version != 9002 {
		t.Fatalf("version %d, want 9002", state.Version)
	}
}

func setVersions(t *testing.T, db *sql.DB, versions ...int64) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM ` + versionTable + ` WHERE version_id > 0`); err != nil {
		t.Fatal(err)
	}
	for _, version := range versions {
		if _, err := db.Exec(`INSERT INTO `+versionTable+` (version_id, is_applied) VALUES (?, 1)`, version); err != nil {
			t.Fatal(err)
		}
	}
}

// A database a newer build migrated is refused for writing, with the
// versions and the way back named, and still reads.
func TestOpenRefusesANewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	newer := KnownVersion() + 1
	setVersions(t, st.db, append(migrationVersions(), newer)...)
	// The newer build declared its migration breaking: a build must know it
	// to write. compat_test.go covers one declared compatible.
	if _, err := st.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", newer)); err != nil {
		t.Fatal(err)
	}
	st.Close()
	migrated.Clear()

	_, err = Open(path)
	var tooNew *SchemaTooNewError
	if !errors.As(err, &tooNew) || tooNew.Version != newer || tooNew.Known != KnownVersion() {
		t.Fatalf("open of a newer schema: %v, want a SchemaTooNewError at %d", err, newer)
	}
	for _, want := range []string{fmt.Sprint(newer), fmt.Sprintf("(%d)", KnownVersion()), "gate-inbox db rollback", "gate-inbox db down --to"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
	if _, err := MigrateDown(context.Background(), path, -1); !errors.As(err, &tooNew) {
		t.Errorf("db down on a newer schema: %v, want it refused", err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("read-only open of a newer schema: %v", err)
	}
	defer ro.Close()
	if _, err := ro.Get("a"); err != nil {
		t.Fatalf("read a newer schema: %v", err)
	}
	status, err := Status(context.Background(), path)
	if err != nil || status.Version != newer || len(status.Pending) != 0 {
		t.Fatalf("status of a newer schema: %+v %v", status, err)
	}
}

// A database and a build that disagree about which migrations exist are
// refused, whichever side has the one the other lacks.
func TestOpenRefusesMigrationsOutOfOrder(t *testing.T) {
	withMigrations(t, map[string]string{
		"09001_one.sql":   "-- +goose Up\nCREATE TABLE t_one (id INTEGER);\n-- +goose Down\nDROP TABLE t_one;\n",
		"09003_three.sql": "-- +goose Up\nCREATE TABLE t_three (id INTEGER);\n-- +goose Down\nDROP TABLE t_three;\n",
	})
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Every migration this build ships is applied, so the only gap either
	// side has is the one under test.
	shipped := slices.DeleteFunc(migrationVersions(), func(version int64) bool { return version >= 9001 })

	t.Run("the database applied one the build lacks", func(t *testing.T) {
		// A build from another branch applied 9002 before this one's 9003.
		setVersions(t, st.db, slices.Concat(shipped, []int64{9001, 9002})...)
		migrated.Clear()
		_, err := Open(path)
		var mismatch *SchemaMismatchError
		if !errors.As(err, &mismatch) || !mismatch.Applied || mismatch.Missing != 9002 {
			t.Fatalf("open: %v, want a mismatch naming the applied 9002", err)
		}
		for _, want := range []string{"migration 9002 applied", "up to 9003", "version 9002"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not say %q", err, want)
			}
		}
	})
	t.Run("the build carries one older than the database's newest", func(t *testing.T) {
		setVersions(t, st.db, slices.Concat(shipped, []int64{9003})...)
		migrated.Clear()
		_, err := Open(path)
		var mismatch *SchemaMismatchError
		if !errors.As(err, &mismatch) || mismatch.Applied || mismatch.Missing != 9001 || mismatch.Version != 9003 {
			t.Fatalf("open: %v, want a mismatch naming the unapplied 9001", err)
		}
		for _, want := range []string{"version 9003", "migration 9001"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not say %q", err, want)
			}
		}
	})
	st.Close()
}

// Snapshots are kept five deep, newest first, and only files named as
// snapshots count.
func TestSnapshotRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var taken []string
	for range keepSnapshots + 2 {
		snapshot, err := takeSnapshot(context.Background(), st.db, path, 7)
		if err != nil {
			t.Fatal(err)
		}
		taken = append(taken, snapshot.Name)
		pruneSnapshots(path, keepSnapshots)
	}
	other := filepath.Join(SnapshotDir(path), "operator-notes.txt")
	if err := os.WriteFile(other, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	pruneSnapshots(path, keepSnapshots)

	snapshots, err := Snapshots(path)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, snapshot := range snapshots {
		names = append(names, snapshot.Name)
		if snapshot.Version != 7 || snapshot.Size == 0 {
			t.Errorf("snapshot %+v", snapshot)
		}
	}
	want := slices.Clone(taken[len(taken)-keepSnapshots:])
	slices.Reverse(want)
	if !slices.Equal(names, want) {
		t.Fatalf("kept %v, want the newest five newest first %v", names, want)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("pruning removed a file that is not a snapshot: %v", err)
	}
}

// A rollback puts back the rows a snapshot holds, for every connection
// including one held open across it, and saves what it replaced as a
// snapshot of its own, so the rollback can be rolled back.
func TestRollbackRestoresDataWrittenBeforeTheSnapshot(t *testing.T) {
	ctx := context.Background()
	path := legacyDatabase(t, legacyFixtures(t)[len(legacyFixtures(t))-1])
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("after", "g1")); err != nil {
		t.Fatal(err)
	}
	st.Close()
	snapshots, err := Snapshots(path)
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("snapshots %v %v, want the one the upgrade took", snapshots, err)
	}
	// Held open across the rollback, the way a session's MCP server holds
	// the database.
	held, err := OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := held.Get("after"); err != nil {
		t.Fatal(err)
	}

	result, err := Rollback(ctx, path, snapshots[0].Name)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if result.Restored.Version != 0 || result.Saved.Version != KnownVersion() {
		t.Fatalf("rollback result %+v", result)
	}
	// The snapshot is in the older build's shape, which Get's columns
	// outrun, so the rows are counted directly.
	sessionRows := func(id string) int {
		t.Helper()
		var n int
		if err := held.db.QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if sessionRows("after") != 0 {
		t.Fatal("a connection held across the rollback still reads the row written after the snapshot")
	}
	if sessionRows("s-old-1") != 1 {
		t.Fatal("a connection held across the rollback lost a row the snapshot holds")
	}
	if state := stateOf(t, held.db); state.Tracked {
		t.Fatalf("the restored database carries a migration record the snapshot did not: %+v", state)
	}
	var check string
	if err := held.db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check after the rollback: %q %v", check, err)
	}

	undo, err := Rollback(ctx, path, result.Saved.Name)
	if err != nil {
		t.Fatalf("roll the rollback back: %v", err)
	}
	if undo.Restored.Version != KnownVersion() {
		t.Fatalf("undo restored version %d", undo.Restored.Version)
	}
	migrated.Clear()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.Get("after"); err != nil {
		t.Fatalf("rolling the rollback back lost the row written after the snapshot: %v", err)
	}
	if _, err := Rollback(ctx, path, "no-such-snapshot.db"); err == nil {
		t.Fatal("a rollback to a snapshot that does not exist succeeded")
	}
}

// db down steps back one migration at a time after a snapshot, and never
// below the baseline.
func TestMigrateDownStepsBackToTheBaseline(t *testing.T) {
	withMigrations(t, map[string]string{"09001_test_widgets.sql": widgets})
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	st.Close()

	result, err := MigrateDown(ctx, path, -1)
	if err != nil {
		t.Fatalf("down: %v", err)
	}
	if result.From != 9001 || result.To != previousVersion(9001) || result.Saved.Version != 9001 {
		t.Fatalf("down result %+v", result)
	}
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if state := stateOf(t, db); state.Version != previousVersion(9001) {
		t.Fatalf("version %d after one step down", state.Version)
	}
	if _, ok := schemaOf(t, db)["table test_widgets"]; ok {
		t.Fatal("the down step left its table")
	}
	if _, err := MigrateDown(ctx, path, 0); err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("down below the baseline: %v, want it refused", err)
	}
	if previousVersion(9001) == BaselineVersion {
		if _, err := MigrateDown(ctx, path, -1); err == nil || !strings.Contains(err.Error(), "baseline") {
			t.Fatalf("a step down from the baseline: %v, want it refused", err)
		}
	}
	// The next Open by this build carries it forward again.
	migrated.Clear()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, err := again.Get("a"); err != nil {
		t.Fatal(err)
	}
	if state := stateOf(t, again.db); state.Version != 9001 {
		t.Fatalf("version %d after reopening, want 9001", state.Version)
	}
}

// Status reads a database without changing it, and names what the next
// Open would apply.
func TestStatusReportsPendingMigrations(t *testing.T) {
	ctx := context.Background()
	path := legacyDatabase(t, legacyFixtures(t)[0])
	status, err := Status(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Exists || status.Tracked || status.Version != 0 || len(status.Pending) != len(Migrations()) {
		t.Fatalf("status of an older database: %+v", status)
	}
	if again, _ := Status(ctx, path); again.Tracked {
		t.Fatal("status migrated the database")
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	status, err = Status(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Tracked || status.Version != KnownVersion() || len(status.Pending) != 0 || len(status.Snapshots) != 1 {
		t.Fatalf("status after the upgrade: %+v", status)
	}
	missing, err := Status(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil || missing.Exists || len(missing.Pending) != len(Migrations()) {
		t.Fatalf("status of a database not created yet: %+v %v", missing, err)
	}
}
