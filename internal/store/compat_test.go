package store

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// holdHelperEnv makes the test binary register as a user of the database it
// names ("-" for none) and then wait, until its stdin closes, as a session's
// MCP server would. With holdChildEnv set it first starts a copy of itself
// as its child, marked as a relay's worker, as a relay in front of a
// session's server does, and reports the child's pid.
const (
	holdHelperEnv = "GATE_INBOX_STORE_HOLD_HELPER"
	holdChildEnv  = "GATE_INBOX_STORE_HOLD_CHILD"
)

func holdHelper(path string) int {
	TrackThisProcess()
	if path != "-" {
		st, err := connect(path)
		if err != nil {
			fmt.Println("error", err)
			return 1
		}
		defer st.Close()
	}
	ready := "ready"
	if os.Getenv(holdChildEnv) != "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Println("error", err)
			return 1
		}
		child := exec.Command(exe, "mcp")
		child.Env = append(slices.DeleteFunc(tmuxtest.Environ(), func(kv string) bool {
			return strings.HasPrefix(kv, holdChildEnv+"=")
		}), RelayWorkerEnv+"=1")
		childIn, _ := child.StdinPipe()
		childOut, _ := child.StdoutPipe()
		if err := child.Start(); err != nil {
			fmt.Println("error", err)
			return 1
		}
		defer func() { childIn.Close(); _ = child.Wait() }()
		if line, _ := bufio.NewReader(childOut).ReadString('\n'); strings.TrimSpace(line) != "ready" {
			fmt.Println("error child", line)
			return 1
		}
		ready = fmt.Sprintf("ready %d", child.Process.Pid)
	}
	fmt.Println(ready)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// startHolder runs exe as a holdHelper, with args as its command line, and
// returns once it is ready, with its child's pid when it started one. It
// ends with the test, or when the returned stop is called.
func startHolder(t *testing.T, exe, path string, args []string, env ...string) (pid, child int, stop func()) {
	t.Helper()
	cmd := exec.Command(exe, append(args, "-test.run=^$")...)
	cmd.Env = append(append(tmuxtest.Environ(), holdHelperEnv+"="+path), env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			stdin.Close()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	word, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	if word != "ready" {
		t.Fatalf("holder: %q %v", line, err)
	}
	child, _ = strconv.Atoi(rest)
	return cmd.Process.Pid, child, stop
}

// asAnotherProcess makes this test's opens those of a process other than the
// board: a session's MCP server, a hook, any CLI verb.
func asAnotherProcess(t *testing.T) {
	t.Helper()
	was := migrationsAllowed.Load()
	migrationsAllowed.Store(false)
	migrated.Clear()
	t.Cleanup(func() {
		migrationsAllowed.Store(was)
		migrated.Clear()
	})
}

// declare marks test migrations compatible or not for the rest of the test.
func declare(t *testing.T, compat map[int64]bool) {
	t.Helper()
	for version, compatible := range compat {
		migrationCompatible[version] = compatible
	}
	t.Cleanup(func() {
		for version := range compat {
			delete(migrationCompatible, version)
		}
	})
}

// withMigrationsUpTo makes this build one that carries only the migrations
// up to known: a build from before the later ones shipped.
func withMigrationsUpTo(t *testing.T, known int64) {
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
	for _, migration := range Migrations() {
		if migration.Version > known {
			delete(source, migration.Name)
		}
	}
	migrationSource = source
	migrated.Clear()
	t.Cleanup(func() {
		migrationSource = real
		migrated.Clear()
	})
}

func floorOfFile(t *testing.T, path string) int64 {
	t.Helper()
	st, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	state, err := readSchemaState(context.Background(), st.db)
	if err != nil {
		t.Fatal(err)
	}
	return state.Floor
}

func versionOfFile(t *testing.T, path string) int64 {
	t.Helper()
	status, err := Status(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return status.Version
}

// olderDatabase is a database this build migrated, stepped back one
// migration, as a board on the previous release leaves it.
func olderDatabase(t *testing.T) (path string, version int64) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	st.Close()
	result, err := MigrateDown(context.Background(), path, -1)
	if err != nil {
		t.Fatal(err)
	}
	migrated.Clear()
	return path, result.To
}

func TestEveryMigrationDeclaresCompatibility(t *testing.T) {
	for _, migration := range Migrations() {
		if _, ok := migrationCompatible[migration.Version]; !ok {
			t.Errorf("%s does not say whether older builds can still read and write after it: add it to migrationCompatible in compat.go", migration.Name)
		}
		if _, ok := migrationRunsWithout[migration.Version]; !ok {
			t.Errorf("%s does not say whether this build works on a database that has not applied it: add it to migrationRunsWithout in compat.go", migration.Name)
		}
	}
	// What 00009 adds is checked for before use (hasArchiveReasons).
	if !migrationRunsWithout[9] {
		t.Error("00009_archive_reasons should be able to wait")
	}
	// 00009 only adds a table no older build reads.
	if !compatibleVersion(9) {
		t.Error("00009_archive_reasons should be compatible")
	}
}

// runsWithout marks migrations as able to wait, or not, for the rest of the
// test.
func runsWithout(t *testing.T, waits map[int64]bool) {
	t.Helper()
	was := maps.Clone(migrationRunsWithout)
	maps.Copy(migrationRunsWithout, waits)
	t.Cleanup(func() {
		clear(migrationRunsWithout)
		maps.Copy(migrationRunsWithout, was)
	})
}

// Only the board, or `db up`, migrates an existing database forward. Any other
// process that opens an older one leaves it exactly as it was: no migration,
// no snapshot, no floor (2026-12-16: a dev build's `spawn` migrated the live
// state.db and the installed board could not start). It works on it as it is
// when the pending migrations may wait, and refuses otherwise.
func TestOnlyTheBoardMigratesAnOlderDatabase(t *testing.T) {
	path, older := olderDatabase(t)
	snapshotsBefore, _ := Snapshots(path)
	floorBefore := floorOfFile(t, path)

	asAnotherProcess(t)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open by another process, with %d pending: %v", older+1, err)
	}
	if _, err := st.Get("a"); err != nil {
		t.Errorf("read a database behind this build: %v", err)
	}
	st.Close()
	if got := versionOfFile(t, path); got != older {
		t.Fatalf("version %d after another process's open, want it left at %d", got, older)
	}

	runsWithout(t, map[int64]bool{older + 1: false})
	migrated.Clear()
	_, err = Open(path)
	var behind *SchemaBehindError
	if !errors.As(err, &behind) || behind.Version != older || behind.Known != KnownVersion() {
		t.Fatalf("open by another process: %v, want a SchemaBehindError at %d", err, older)
	}
	for _, want := range []string{"older than this gate-inbox build", "gate-inbox db up", "GATE_INBOX_HOME"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if got := versionOfFile(t, path); got != older {
		t.Fatalf("version %d after a refused open, want it left at %d", got, older)
	}
	if got := floorOfFile(t, path); got != floorBefore {
		t.Fatalf("floor %d after a refused open, want it left at %d", got, floorBefore)
	}
	if snapshots, _ := Snapshots(path); len(snapshots) != len(snapshotsBefore) {
		t.Fatalf("a refused open took a snapshot: %d, was %d", len(snapshots), len(snapshotsBefore))
	}
	// Reads still work.
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ro.Get("a"); err != nil {
		t.Errorf("read an older database: %v", err)
	}
	ro.Close()

	// A new, empty file is still built by whoever opens it first.
	fresh, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("another process building a new database: %v", err)
	}
	fresh.Close()

	AllowMigrations()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("open by the board: %v", err)
	}
	st.Close()
	if got := versionOfFile(t, path); got != KnownVersion() {
		t.Fatalf("version %d after the board's open, want %d", got, KnownVersion())
	}
}

// A legacy database, from before versioned migrations, is older too.
func TestOnlyTheBoardMigratesALegacyDatabase(t *testing.T) {
	path := legacyDatabase(t, legacyFixtures(t)[0])
	asAnotherProcess(t)
	if _, err := Open(path); !errors.As(err, new(*SchemaBehindError)) {
		t.Fatalf("open of a legacy database by another process: %v, want a SchemaBehindError", err)
	}
	if status, err := Status(context.Background(), path); err != nil || status.Tracked {
		t.Fatalf("a refused open stamped the legacy database: %+v %v", status, err)
	}
}

// The floor is recorded with every migration and stepped back with db down.
func TestTheMinimumCompatibleBuildIsRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got, want := floorOfFile(t, path), floorOf(migrationVersions()); got != want || got == 0 {
		t.Fatalf("floor %d after building a database, want %d", got, want)
	}

	withMigrations(t, map[string]string{"09001_breaking.sql": widgets})
	declare(t, map[int64]bool{9001: false})
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got := floorOfFile(t, path); got != 9001 {
		t.Fatalf("floor %d after a breaking migration, want 9001", got)
	}
	if _, err := MigrateDown(context.Background(), path, 9); err != nil {
		t.Fatal(err)
	}
	if got, want := floorOfFile(t, path), floorOf(migrationVersions()[:len(migrationVersions())-1]); got != want {
		t.Fatalf("floor %d after stepping back past it, want %d", got, want)
	}
}

// A build keeps reading and writing a database a newer build has migrated,
// as long as every migration it does not know was declared compatible
// (2026-12-15: a board migrated state.db from 8 to 9, a new table, and every
// session's MCP server on the older build refused it).
func TestAnOlderBuildWritesANewerCompatibleDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path) // this build: every migration after 8 compatible
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	top := latest()

	t.Run("00009 beside a build that knows only 8", func(t *testing.T) {
		withMigrationsUpTo(t, 8)
		asAnotherProcess(t)
		st, err := Open(path)
		if err != nil {
			t.Fatalf("a build at 8 opening a database at 9: %v", err)
		}
		defer st.Close()
		if err := st.CreateSession(sample("from-8", "g1")); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := st.Get("from-8"); err != nil {
			t.Fatalf("read: %v", err)
		}
		status, err := Status(context.Background(), path)
		if err != nil || !status.Compatible || status.Version != top || status.Known != 8 {
			t.Fatalf("status %+v %v, want a newer compatible database", status, err)
		}
		if _, err := MigrateDown(context.Background(), path, -1); !errors.As(err, new(*SchemaTooNewError)) {
			t.Errorf("db down by a build that does not carry the top migration: %v, want it refused", err)
		}
	})

	withMigrations(t, map[string]string{"09001_widgets.sql": widgets})
	declare(t, map[int64]bool{9001: true})
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	migrationSource = realMigrationSource(t)
	migrated.Clear()
	t.Run("a compatible migration it does not know", func(t *testing.T) {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer st.Close()
		if err := st.CreateSession(sample("b", "g1")); err != nil {
			t.Fatalf("write: %v", err)
		}
	})
}

// realMigrationSource is the build's own set, whatever a test swapped in.
func realMigrationSource(t *testing.T) fs.FS {
	t.Helper()
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// A migration declared breaking still locks out a build that does not
// carry it, even after compatible ones.
func TestAnOlderBuildRefusesABreakingMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	withMigrations(t, map[string]string{
		"09001_widgets.sql":  widgets,
		"09002_breaking.sql": "-- +goose Up\nCREATE TABLE t_two (id INTEGER);\n-- +goose Down\nDROP TABLE t_two;\n",
	})
	declare(t, map[int64]bool{9001: true, 9002: false})
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	withMigrationsUpTo(t, 9001)
	_, err = Open(path)
	var tooNew *SchemaTooNewError
	if !errors.As(err, &tooNew) || tooNew.Version != 9002 || tooNew.Known != 9001 {
		t.Fatalf("open: %v, want a SchemaTooNewError at 9002", err)
	}
}

// A board about to apply a migration older builds cannot work beside refuses
// while a process from such a build still uses the database, and names it;
// the operator's flag overrides that, and a compatible migration never asks.
func TestABreakingMigrationWaitsForOlderBuilds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A session's MCP server of this build, which knows up to top.
	top := latest()
	pid, _, stop := startHolder(t, exe, path, nil)

	withMigrations(t, map[string]string{"09001_breaking.sql": widgets})
	t.Run("compatible", func(t *testing.T) {
		declare(t, map[int64]bool{9001: true})
		if err := checkOlderBuilds(path, stateAt(t, path), Migrations()); err != nil {
			t.Fatalf("a compatible migration was held: %v", err)
		}
	})
	declare(t, map[int64]bool{9001: false})

	_, err = Open(path)
	var live *LiveOlderBuildsError
	if !errors.As(err, &live) || live.Migration != 9001 || len(live.Processes) != 1 || live.Processes[0].PID != pid || live.Processes[0].Known != top {
		t.Fatalf("open: %v, want a LiveOlderBuildsError naming pid %d at %d", err, pid, top)
	}
	for _, want := range []string{fmt.Sprintf("pid %d", pid), "--allow-breaking-migration", "migration 9001"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if got := versionOfFile(t, path); got != top {
		t.Fatalf("version %d after a refused migration, want %d", got, top)
	}
	if snapshots, _ := Snapshots(path); len(snapshots) != 0 {
		t.Fatalf("a refused migration took %d snapshots", len(snapshots))
	}

	t.Run("allowed", func(t *testing.T) {
		copyPath := filepath.Join(t.TempDir(), "state.db")
		copyDB(t, path, copyPath)
		// The holder registered against the original path, so register a
		// live one against the copy by hand.
		holdRegistration(t, copyPath, registration{PID: 999999999, Known: 9, Command: "gate-inbox mcp"})
		if _, err := Open(copyPath); !errors.As(err, new(*LiveOlderBuildsError)) {
			t.Fatalf("open: %v, want it held", err)
		}
		breakingAllowed.Store(true)
		t.Cleanup(func() { breakingAllowed.Store(false) })
		st, err := Open(copyPath)
		if err != nil {
			t.Fatalf("open with the override: %v", err)
		}
		st.Close()
	})

	stop()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("open once the older build has gone: %v", err)
	}
	st.Close()
	if got := versionOfFile(t, path); got != 9001 {
		t.Fatalf("version %d, want 9001", got)
	}
	if entries, _ := os.ReadDir(procsDir(path)); len(entries) != 0 {
		// The holder's entry went stale when it exited and was removed;
		// this test process is not a tracked one.
		t.Errorf("%d entries left in %s, want none", len(entries), procsDir(path))
	}
}

// Builds from before registration (every one up to 9) are found in the
// process table, by executable name and state directory.
func TestUnregisteredOlderBuildsAreFound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the process table is read from /proc")
	}
	home := t.TempDir()
	path := filepath.Join(home, "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A different binary named like the installed one.
	exe := filepath.Join(t.TempDir(), "gate-inbox")
	copyFile(t, self, exe, 0o755)
	pid, _, _ := startHolder(t, exe, "-", []string{"mcp"}, "GATE_INBOX_HOME="+home)
	// One for another state directory is not this database's.
	other, _, _ := startHolder(t, exe, "-", []string{"mcp"}, "GATE_INBOX_HOME="+t.TempDir())
	// Relays never open the database: an adopted session's, and a launched
	// session's front, which has its worker as a child. The worker counts.
	relay, _, _ := startHolder(t, exe, "-", []string{"mcp-relay"}, "GATE_INBOX_HOME="+home)
	front, worker, _ := startHolder(t, exe, "-", []string{"mcp"}, "GATE_INBOX_HOME="+home, holdChildEnv+"=1")

	found := map[int]LiveProcess{}
	for _, proc := range LiveProcesses(path) {
		found[proc.PID] = proc
	}
	for _, skipped := range []int{other, relay, front} {
		if _, ok := found[skipped]; ok {
			t.Errorf("found pid %d, which is another state directory's or a relay: %+v", skipped, found[skipped])
		}
	}
	for _, want := range []int{pid, worker} {
		if proc, ok := found[want]; !ok || proc.Known != 0 || !strings.Contains(proc.Command, exe) {
			t.Errorf("pid %d not found as an unknown build: %+v", want, proc)
		}
	}

	// Such a build reads goose's version table alone, so a compatible
	// migration, recorded beside it, does not wait for it.
	withMigrations(t, map[string]string{"09001_widgets.sql": widgets, "09002_breaking.sql": "-- +goose Up\nCREATE TABLE t_two (id INTEGER);\n-- +goose Down\nDROP TABLE t_two;\n"})
	declare(t, map[int64]bool{9001: true, 9002: false})
	if err := checkOlderBuilds(path, stateAt(t, path), Migrations()[:len(Migrations())-1]); err != nil {
		t.Fatalf("a compatible migration was held for pid %d: %v", pid, err)
	}
	// A breaking one, stamped in that table, does.
	_, err = Open(path)
	var live *LiveOlderBuildsError
	if !errors.As(err, &live) || live.Migration != 9002 {
		t.Fatalf("open: %v, want it held for pid %d", err, pid)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("pid %d", pid)) {
		t.Errorf("refusal %q does not name pid %d", err, pid)
	}
}

func stateAt(t *testing.T, path string) schemaState {
	t.Helper()
	st, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	state, err := readSchemaState(context.Background(), st.db)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// holdRegistration writes a registry entry and holds its lock, as a live
// process from another build would, until the test ends or release is called.
func holdRegistration(t *testing.T, dbPath string, reg registration) (release func()) {
	t.Helper()
	dir := procsDir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%d.1", reg.PID)), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	release = func() { file.Close() }
	t.Cleanup(release)
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(reg)
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return release
}

func copyDB(t *testing.T, from, to string) {
	t.Helper()
	st, err := OpenReadOnly(from)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.Exec(`VACUUM INTO ?`, to); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, mode); err != nil {
		t.Fatal(err)
	}
}

// A board whose migration live older builds hold still opens the database:
// on the schema it found, with what the pending migration adds switched
// off, and the migration lands on its own once they have gone. On
// 2026-12-16 the board refused to start while any session's older MCP
// server was live, which lasts until every session restarts.
func TestTheBoardStartsWhileOlderBuildsHoldTheMigration(t *testing.T) {
	path, _ := olderDatabase(t)
	// Back to the horizon, so every migration after it is pending.
	result, err := MigrateDown(context.Background(), path, legacyHorizon)
	if err != nil {
		t.Fatal(err)
	}
	migrated.Clear()
	older := result.To
	if older != legacyHorizon {
		t.Fatalf("stepped back to %d, want %d: the test is about what came after it", older, legacyHorizon)
	}
	// 00009 alone no longer waits for a build from before registration
	// (sidetable.go), so a breaking migration that may wait is what holds it
	// here, with 00009 pending beside it.
	withMigrations(t, map[string]string{"09001_breaking.sql": widgets})
	declare(t, map[int64]bool{9001: false})
	runsWithout(t, map[int64]bool{9001: true})
	// A session's MCP server from before registration, as every live one
	// on the operator's machine was.
	release := holdRegistration(t, path, registration{PID: 999999998, Command: "gate-inbox mcp"})
	snapshotsBefore, _ := Snapshots(path)

	st, err := Open(path)
	if err != nil {
		t.Fatalf("the board's open while an older build is live: %v", err)
	}
	defer st.Close()
	if got := versionOfFile(t, path); got != older {
		t.Fatalf("version %d while an older build is live, want it left at %d", got, older)
	}
	if snapshots, _ := Snapshots(path); len(snapshots) != len(snapshotsBefore) {
		t.Fatalf("a held migration took a snapshot: %d, was %d", len(snapshots), len(snapshotsBefore))
	}
	held := DeferredMigration(path)
	if held == nil || len(held.Processes) != 1 || held.Processes[0].PID != 999999998 {
		t.Fatalf("DeferredMigration = %v, want the older build named", held)
	}

	// Everything works; archive reasons are off.
	if err := st.CreateSession(sample("b", "g1")); err != nil {
		t.Fatalf("write behind the build: %v", err)
	}
	if _, err := st.ArchiveSession("b"); err != nil {
		t.Fatalf("archive behind the build: %v", err)
	}
	if err := st.RecordArchiveReason([]string{"b"}, "a reason"); err != nil {
		t.Fatalf("RecordArchiveReason with no table: %v", err)
	}
	if reasons, err := st.ArchiveReasons(); err != nil || len(reasons) != 0 {
		t.Fatalf("ArchiveReasons with no table = %v, %v; want none", reasons, err)
	}
	if why, err := st.ArchiveReason("b"); err != nil || why != "" {
		t.Fatalf("ArchiveReason with no table = %q, %v; want none", why, err)
	}
	if err := st.Delete("b"); err != nil {
		t.Fatalf("delete with no archive_reasons table: %v", err)
	}
	// Presence and dialog views go unrecorded.
	now := time.Now()
	for name, write := range map[string]func() error{
		"SavePresence":  func() error { return st.SavePresence(now, now, "hid") },
		"DialogUp":      func() error { return st.DialogUp("a", now) },
		"DialogViewed":  func() error { return st.DialogViewed("a", now) },
		"DialogCleared": func() error { return st.DialogCleared("a", now) },
	} {
		if err := write(); err != nil {
			t.Fatalf("%s with no table: %v", name, err)
		}
	}
	if open, err := st.OpenDialogs(); err != nil || len(open) != 0 {
		t.Fatalf("OpenDialogs with no table = %v, %v; want none", open, err)
	}

	// Asked to migrate now, it still refuses: never while older builds are
	// live.
	if err := MigrateNow(path); !errors.As(err, new(*LiveOlderBuildsError)) {
		t.Fatalf("MigrateNow while an older build is live: %v, want a LiveOlderBuildsError", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- MigrateWhenClear(ctx, path, 20*time.Millisecond, func(err error) { t.Errorf("MigrateWhenClear reported %v", err) })
	}()
	time.Sleep(100 * time.Millisecond)
	if got := versionOfFile(t, path); got != older {
		t.Fatalf("version %d while the older build is still live, want %d", got, older)
	}

	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("MigrateWhenClear: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the migration never landed after the older build went")
	}
	if got := versionOfFile(t, path); got != KnownVersion() {
		t.Fatalf("version %d once the older build has gone, want %d", got, KnownVersion())
	}
	if DeferredMigration(path) != nil {
		t.Error("DeferredMigration still set after the migration landed")
	}
	// The store the board opened behind picks up what the migration added.
	if err := st.CreateSession(sample("c", "g1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ArchiveSession("c"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordArchiveReason([]string{"c"}, "a reason"); err != nil {
		t.Fatal(err)
	}
	if why, _ := st.ArchiveReason("c"); why != "a reason" {
		t.Fatalf("ArchiveReason after the migration = %q, want it saved", why)
	}
}

// A migration that cannot wait still holds the board's start while older
// builds are live: running on without it would break this build.
func TestAMigrationThatCannotWaitStillRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	holdRegistration(t, path, registration{PID: 999999997, Command: "gate-inbox mcp"})
	withMigrations(t, map[string]string{"09001_widgets.sql": widgets})
	declare(t, map[int64]bool{9001: false})
	if _, err := Open(path); !errors.As(err, new(*LiveOlderBuildsError)) {
		t.Fatalf("open: %v, want a LiveOlderBuildsError", err)
	}
	runsWithout(t, map[int64]bool{9001: true})
	migrated.Clear()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("open once 9001 may wait: %v", err)
	}
	st.Close()
	if got := versionOfFile(t, path); got != latest() {
		t.Fatalf("version %d, want it left at %d", got, latest())
	}
}
