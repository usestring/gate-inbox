package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	sqlite "modernc.org/sqlite"
)

// keepSnapshots is how many snapshots a migration leaves behind, newest
// first. Each is a full copy of state.db, so the count is what bounds them.
const keepSnapshots = 5

// snapshotTime is the UTC timestamp in a snapshot's name.
const snapshotTime = "20060102T150405Z"

// snapshotName is <version>-<UTC timestamp>.db, with -<n> before the
// extension for a second snapshot of one version in the same second.
var snapshotName = regexp.MustCompile(`^(\d+)-(\d{8}T\d{6}Z)(?:-(\d+))?\.db$`)

// SnapshotDir holds the snapshots of the database at dbPath: a directory
// beside it named after it, state.db.snapshots for state.db.
func SnapshotDir(dbPath string) string {
	return dbPath + ".snapshots"
}

// Snapshot is one copy of the database, taken before its schema changed.
type Snapshot struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Version is the schema version the database was at when the copy was
	// taken, and so the version a rollback to it returns to. 0 is a
	// database from before versioned migrations.
	Version int64     `json:"version"`
	TakenAt time.Time `json:"taken_at"`
	Size    int64     `json:"size"`
	seq     int
}

// takeSnapshot copies the database into SnapshotDir with VACUUM INTO, under
// the version it is at now. It must not run inside a transaction: VACUUM
// INTO refuses to.
func takeSnapshot(ctx context.Context, db *sql.DB, dbPath string, version int64) (Snapshot, error) {
	dir := SnapshotDir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Snapshot{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	// A second snapshot in the same second numbers itself past every one
	// already taken in it, whatever its version, so the names keep the order
	// they were taken in even after pruning frees a lower number.
	existing, err := Snapshots(dbPath)
	if err != nil {
		return Snapshot{}, err
	}
	seq := 0
	for _, other := range existing {
		if other.TakenAt.Equal(now) {
			seq = max(seq, other.seq+1)
		}
	}
	name := fmt.Sprintf("%d-%s.db", version, now.Format(snapshotTime))
	if seq > 0 {
		name = fmt.Sprintf("%d-%s-%d.db", version, now.Format(snapshotTime), seq)
	}
	final := filepath.Join(dir, name)
	// Written under a name no listing matches and renamed into place, so a
	// copy cut short by a crash is never offered as a snapshot.
	tmp := filepath.Join(dir, "."+name+".tmp")
	_ = os.Remove(tmp)
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		_ = os.Remove(tmp)
		return Snapshot{}, err
	}
	// VACUUM INTO does not fsync what it writes.
	if err := syncFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return Snapshot{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return Snapshot{}, err
	}
	_ = syncFile(dir)
	info, err := os.Stat(final)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Name: name, Path: final, Version: version, TakenAt: now, Size: info.Size()}, nil
}

func syncFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

// Snapshots lists the snapshots of the database at dbPath, newest first.
// Files in the directory that are not snapshots are left out.
func Snapshots(dbPath string) ([]Snapshot, error) {
	dir := SnapshotDir(dbPath)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var snapshots []Snapshot
	for _, entry := range entries {
		match := snapshotName.FindStringSubmatch(entry.Name())
		if match == nil || !entry.Type().IsRegular() {
			continue
		}
		version, _ := strconv.ParseInt(match[1], 10, 64)
		takenAt, err := time.Parse(snapshotTime, match[2])
		if err != nil {
			continue
		}
		seq, _ := strconv.Atoi(match[3])
		info, err := entry.Info()
		if err != nil {
			continue
		}
		snapshots = append(snapshots, Snapshot{Name: entry.Name(), Path: filepath.Join(dir, entry.Name()),
			Version: version, TakenAt: takenAt, Size: info.Size(), seq: seq})
	}
	slices.SortFunc(snapshots, func(a, b Snapshot) int {
		if c := b.TakenAt.Compare(a.TakenAt); c != 0 {
			return c
		}
		return b.seq - a.seq
	})
	return snapshots, nil
}

// pruneSnapshots deletes all but the newest keep snapshots. A snapshot it
// cannot delete is left for the next pass.
func pruneSnapshots(dbPath string, keep int) {
	snapshots, err := Snapshots(dbPath)
	if err != nil || len(snapshots) <= keep {
		return
	}
	for _, old := range snapshots[keep:] {
		_ = os.Remove(old.Path)
	}
}

// SchemaStatus is what `gate-inbox db status` reports.
type SchemaStatus struct {
	Path string `json:"path"`
	// Exists is false before the first start has created the database.
	Exists bool `json:"exists"`
	// Version is the newest migration applied, 0 for a database from before
	// versioned migrations or one not created yet.
	Version int64 `json:"version"`
	// Tracked is whether the database carries a migration record at all.
	Tracked bool `json:"tracked"`
	// Known is the newest migration this build carries.
	Known int64 `json:"known"`
	// MinBuild is the oldest schema version a build must know to write to
	// the database, 0 where no build recorded it; see compat.go.
	MinBuild int64 `json:"min_build"`
	// Compatible is a database newer than this build whose every migration
	// past it was declared compatible, so this build still writes to it.
	Compatible bool `json:"compatible"`
	// Pending are the migrations the next Open applies.
	Pending   []Migration `json:"pending"`
	Snapshots []Snapshot  `json:"snapshots"`
}

// Status reads the database's schema version without migrating it or
// taking any lock, so it answers for a database newer than this build too.
func Status(ctx context.Context, dbPath string) (SchemaStatus, error) {
	status := SchemaStatus{Path: dbPath, Known: KnownVersion()}
	var err error
	if status.Snapshots, err = Snapshots(dbPath); err != nil {
		return status, err
	}
	if _, err := os.Stat(dbPath); errors.Is(err, fs.ErrNotExist) {
		status.Pending = Migrations()
		return status, nil
	}
	status.Exists = true
	st, err := OpenReadOnly(dbPath)
	if err != nil {
		return status, err
	}
	defer st.Close()
	state, err := readSchemaState(ctx, st.db)
	if err != nil {
		return status, err
	}
	status.Version, status.Tracked, status.MinBuild = state.Version, state.Tracked, state.Floor
	status.Compatible = state.newerButCompatible(status.Known)
	waiting := pending(state, Migrations())
	for _, migration := range Migrations() {
		if slices.Contains(waiting, migration.Version) {
			status.Pending = append(status.Pending, migration)
		}
	}
	return status, nil
}

// RollbackResult is what Rollback did.
type RollbackResult struct {
	// Restored is the snapshot the database now holds.
	Restored Snapshot `json:"restored"`
	// Saved is the database as it was just before, snapshotted first. It is
	// empty when there was nothing to save.
	Saved Snapshot `json:"saved"`
}

// Rollback replaces the contents of the database at dbPath with a snapshot,
// named by its file name in SnapshotDir or by path. The database as it was is
// snapshotted first, so a rollback can itself be rolled back.
//
// The board must be stopped, which the caller checks: a running board holds
// what it read in memory and would write it back. The copy goes in through
// SQLite's online backup API rather than by renaming files: a session's MCP
// server may still hold the database open, and a file renamed or unlinked
// under an open connection corrupts it, because that connection's last close
// checkpoints and deletes the -wal by path, which is by then the new file's
// (https://www.sqlite.org/howtocorrupt.html, section 2.4). The backup writes
// every page in one transaction under the database's own locks and journal,
// so the restore is atomic, -wal and -shm included, and every other
// connection reads the restored database from its next transaction.
//
// It does not prune: the snapshot it restored may be the oldest kept.
func Rollback(ctx context.Context, dbPath, snapshot string) (RollbackResult, error) {
	var result RollbackResult
	source, err := resolveSnapshot(dbPath, snapshot)
	if err != nil {
		return result, err
	}
	if source.Version, err = checkRestorable(ctx, source.Path); err != nil {
		return result, err
	}
	result.Restored = source
	st, err := connect(dbPath)
	if err != nil {
		return result, err
	}
	defer st.Close()
	unlock, err := lockSchema(dbPath, lockWait)
	if err != nil {
		return result, err
	}
	defer unlock()
	state, err := readSchemaState(ctx, st.db)
	if err != nil {
		return result, err
	}
	if !state.Empty {
		if result.Saved, err = takeSnapshot(ctx, st.db, dbPath, state.Version); err != nil {
			return result, fmt.Errorf("snapshot %s before the rollback: %w", dbPath, err)
		}
	}
	if err := restoreInto(ctx, st.db, source.Path); err != nil {
		return result, fmt.Errorf("restore %s into %s: %w", source.Name, dbPath, err)
	}
	config.Forget()
	// The restore wrote the whole database into the write-ahead log. Fold it
	// back now rather than leave it for whoever commits next; a reader still
	// holding an older frame only stops the truncate, never the restore.
	_, _ = st.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	forgetMigrated(dbPath)
	return result, nil
}

// resolveSnapshot finds a snapshot by its name in SnapshotDir, or by path.
func resolveSnapshot(dbPath, snapshot string) (Snapshot, error) {
	path := snapshot
	if !strings.ContainsRune(snapshot, filepath.Separator) {
		path = filepath.Join(SnapshotDir(dbPath), snapshot)
	}
	info, err := os.Stat(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("no snapshot %s: %w (`gate-inbox db backups` lists them)", snapshot, err)
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("snapshot %s is not a file", path)
	}
	found := Snapshot{Name: filepath.Base(path), Path: path, Size: info.Size()}
	if match := snapshotName.FindStringSubmatch(found.Name); match != nil {
		found.TakenAt, _ = time.Parse(snapshotTime, match[2])
	}
	return found, nil
}

// checkRestorable refuses a snapshot that is damaged, is not a database, or
// is newer than this build could open afterwards, and returns its schema
// version, read from the file rather than trusted from its name.
func checkRestorable(ctx context.Context, path string) (int64, error) {
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var verdict string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&verdict); err != nil {
		return 0, fmt.Errorf("snapshot %s is not a readable database: %w", path, err)
	}
	if verdict != "ok" {
		return 0, fmt.Errorf("snapshot %s failed its integrity check: %s", path, verdict)
	}
	state, err := readSchemaState(ctx, db)
	if err != nil {
		return 0, err
	}
	if state.Empty {
		return 0, fmt.Errorf("snapshot %s holds no tables", path)
	}
	if known := KnownVersion(); state.Version > known {
		return 0, fmt.Errorf("snapshot %s is at schema version %d, newer than this build knows (%d); restore it with the build that wrote it", path, state.Version, known)
	}
	return state.Version, nil
}

func readOnlyDSN(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
}

// restorer is the part of modernc's connection that runs SQLite's backup
// API in the restore direction.
type restorer interface {
	NewRestore(srcURI string) (*sqlite.Backup, error)
}

func restoreInto(ctx context.Context, db *sql.DB, source string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driverConn any) error {
		r, ok := driverConn.(restorer)
		if !ok {
			return fmt.Errorf("the sqlite driver (%T) cannot restore a backup", driverConn)
		}
		backup, err := r.NewRestore(readOnlyDSN(source))
		if err != nil {
			return err
		}
		// One step of every page: a single write transaction on the
		// database, so no reader ever sees half a restore.
		if _, err := backup.Step(-1); err != nil {
			_ = backup.Finish()
			return err
		}
		return backup.Finish()
	})
}

// DownResult is what MigrateDown did.
type DownResult struct {
	From  int64    `json:"from"`
	To    int64    `json:"to"`
	Saved Snapshot `json:"saved"`
	// ConfigFile is the file the operator's config was written back to, for
	// a step below the config tables; "" otherwise, or when config.toml was
	// still the imported file and already held the same settings.
	ConfigFile string `json:"config_file,omitempty"`
}

// MigrateDown runs the down step of every migration above version to,
// newest first, each in its own transaction, after snapshotting the
// database. A negative to steps back one migration. It never goes below
// BaselineVersion: there is no older versioned schema to return to, and the
// baseline's down step drops every table.
//
// The board must be stopped, which the caller checks. The next Open by this
// build migrates the database forward again, so it is for handing the
// database to an older build.
func MigrateDown(ctx context.Context, dbPath string, to int64) (DownResult, error) {
	var result DownResult
	if _, err := os.Stat(dbPath); err != nil {
		return result, err
	}
	st, err := connect(dbPath)
	if err != nil {
		return result, err
	}
	defer st.Close()
	unlock, err := lockSchema(dbPath, lockWait)
	if err != nil {
		return result, err
	}
	defer unlock()
	state, err := readSchemaState(ctx, st.db)
	if err != nil {
		return result, err
	}
	result.From = state.Version
	// Down steps run this build's own files, so they need a database whose
	// applied set this build carries.
	if _, err := state.upToDate(dbPath, Migrations()); err != nil {
		return result, err
	}
	if known := KnownVersion(); state.Version > known {
		// Newer but compatible: this build can write to it, but its down
		// steps cover only the migrations it carries.
		return result, &SchemaTooNewError{Path: dbPath, Version: state.Version, Known: known}
	}
	if state.legacy() || state.Empty {
		return result, fmt.Errorf("%s has no versioned migrations to step back", dbPath)
	}
	if to < 0 {
		to = previousVersion(state.Version)
	}
	if to < BaselineVersion {
		return result, fmt.Errorf("version %d is the baseline, the oldest versioned schema; to go further back, restore a snapshot with `gate-inbox db rollback`", BaselineVersion)
	}
	if to >= state.Version {
		return result, fmt.Errorf("%s is already at version %d, not above %d", dbPath, state.Version, to)
	}
	result.To = to
	if result.Saved, err = takeSnapshot(ctx, st.db, dbPath, state.Version); err != nil {
		return result, fmt.Errorf("snapshot %s before stepping it down: %w", dbPath, err)
	}
	pruneSnapshots(dbPath, keepSnapshots)
	if version := configMigration(); version > 0 && state.Version >= version && to < version {
		if result.ConfigFile, err = writeBackConfig(filepath.Dir(dbPath), st, time.Now()); err != nil {
			return result, err
		}
	}
	migrator, err := newMigrator(st.db)
	if err != nil {
		return result, err
	}
	if _, err := migrator.DownTo(ctx, to); err != nil {
		return result, fmt.Errorf("step %s down to %d: %w", dbPath, to, err)
	}
	if err := recordFloor(ctx, st.db); err != nil {
		return result, err
	}
	config.Forget()
	forgetMigrated(dbPath)
	return result, nil
}

// previousVersion is the newest migration below version.
func previousVersion(version int64) int64 {
	var previous int64
	for _, migration := range Migrations() {
		if migration.Version < version {
			previous = migration.Version
		}
	}
	return previous
}

// forgetMigrated drops this process's record of having brought the database
// up to date, so its next Open checks the version again.
func forgetMigrated(dbPath string) {
	if abs, err := filepath.Abs(dbPath); err == nil {
		migrated.Delete(abs)
	}
}
