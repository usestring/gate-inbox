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
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
)

// ConfigFileName is the operator's config file as releases before the
// store kept it, and the one name an import reads.
const ConfigFileName = "config.toml"

// importedSuffix marks a file an import read: config.toml becomes
// config.toml.imported-20261209T101500Z. It is never deleted.
const importedSuffix = ".imported-"

// importStamp is the UTC time an import's file names carry.
const importStamp = "20060102T150405Z"

func init() {
	config.UseSource(openConfigSource)
}

// configSource is a config directory's store, as the config package reads
// it.
type configSource struct {
	dir   string
	store *Store
	// revision is the revision query, prepared once: it runs on every load,
	// and parsing it again each time cost more than running it.
	revision *sql.Stmt
}

func openConfigSource(dir string) (config.Source, error) {
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, err
	}
	revision, err := st.db.Prepare(configRevisionQuery)
	if err != nil {
		st.Close()
		return nil, err
	}
	return &configSource{dir: dir, store: st, revision: revision}, nil
}

func (c *configSource) Name() string { return c.store.path }

func (c *configSource) Close() error {
	c.revision.Close()
	return c.store.Close()
}

// Revision is the store's revision once it holds the operator's config.
// Until the board's first start imports it, the config is still the file
// the board will import, read as it is: every process reads the same config
// before the import as after, and none but the board moves the file. A
// session's MCP server on this build must never import a config.toml an
// older board -- after a rollback -- is still reading.
func (c *configSource) Revision() (config.Revision, error) {
	revision, configured, err := scanConfigRevision(c.revision.QueryRow())
	if err != nil || configured {
		return revision, err
	}
	if file := pendingConfig(c.dir); file != "" {
		return config.FileSource(file).Revision()
	}
	return revision, nil
}

func (c *configSource) Overrides() (config.Overrides, config.Revision, error) {
	return c.store.ConfigOverrides()
}

// pendingConfig is the file the board's next start imports into a store
// that holds no config yet: config.toml, or failing that the newest file an
// earlier import renamed. "" when there is neither. A config.toml of nothing
// but defaults gives way to an imported file: it is the template an older
// build writes once the import has renamed the operator's file, and taking
// it would put the board on the defaults.
func pendingConfig(dir string) string {
	path := filepath.Join(dir, ConfigFileName)
	newest, _ := newestImported(dir)
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		if newest == "" || !holdsOnlyDefaults(path) {
			return path
		}
	}
	return newest
}

// ImportConfigDir moves the config file in dir into a store that holds no
// config yet, and reports whether it did. It is the one-time move each
// operator's board makes on its first start of a build that keeps config in
// the store, and nothing else calls it but `gate-inbox config import`:
//
//   - Only the keys whose value differs from the defaults are stored, each
//     as an override with source "import"; see config.PlanImport, which
//     refuses an import that would change any setting the board resolves.
//   - It runs under the schema lock with a snapshot of the store taken just
//     before, so `gate-inbox db rollback` can return to the store as it was.
//   - The file is renamed to config.toml.imported-<UTC time>, never deleted,
//     and a report beside it lists every key kept and every key left out.
//
// With no config.toml, the newest file an earlier import renamed is read
// instead and left where it is: a store rolled back past its import, or
// deleted to start over, gets the operator's config back rather than the
// defaults.
func (s *Store) ImportConfigDir(dir string, now time.Time) (ConfigImport, bool, error) {
	if _, configured, err := s.ConfigRevision(); err != nil || configured {
		return ConfigImport{}, false, err
	}
	path := pendingConfig(dir)
	if path == "" {
		return ConfigImport{}, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigImport{}, false, err
	}
	rename := filepath.Base(path) == ConfigFileName
	plan, err := config.PlanImport(path, data)
	if err != nil {
		return ConfigImport{}, false, err
	}
	unlock, err := lockSchema(s.path, lockWait)
	if err != nil {
		return ConfigImport{}, false, err
	}
	defer unlock()
	// Another process may have imported while this one planned.
	if _, configured, err := s.ConfigRevision(); err != nil || configured {
		return ConfigImport{}, false, err
	}
	// VACUUM INTO refuses to run inside a transaction, so the snapshot is
	// taken here, before the import's.
	ctx := context.Background()
	state, err := readSchemaState(ctx, s.db)
	if err != nil {
		return ConfigImport{}, false, err
	}
	snapshot, err := takeSnapshot(ctx, s.db, s.path, state.Version)
	if err != nil {
		return ConfigImport{}, false, fmt.Errorf("snapshot %s before importing %s: %w", s.path, path, err)
	}
	pruneSnapshots(s.path, keepSnapshots)
	stamp := now.UTC().Format(importStamp)
	imp := ConfigImport{At: now, Snapshot: snapshot.Name, Report: "config-import-" + stamp + ".txt"}
	file := ImportedFile{Name: filepath.Base(path), RenamedTo: filepath.Base(path)}
	if rename {
		file.RenamedTo = ConfigFileName + importedSuffix + stamp
	}
	imp.Files = []ImportedFile{file}
	files, err := json.Marshal(imp.Files)
	if err != nil {
		return ConfigImport{}, false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ConfigImport{}, false, err
	}
	defer tx.Rollback()
	change, err := changeConfig(tx, ConfigSourceImport, now, func(config.Overrides) (config.Overrides, error) {
		return plan.Overrides, nil
	}, nil)
	switch {
	case errors.Is(err, ErrConfigUnchanged):
	case err != nil:
		return ConfigImport{}, false, err
	default:
		imp.Change = change.ID
	}
	res, err := tx.Exec(`INSERT INTO config_imports (at, change, files, report, snapshot) VALUES (?, ?, ?, ?, ?)`,
		now.UnixNano(), imp.Change, string(files), imp.Report, imp.Snapshot)
	if err != nil {
		return ConfigImport{}, false, err
	}
	if imp.ID, err = res.LastInsertId(); err != nil {
		return ConfigImport{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ConfigImport{}, false, err
	}
	config.Forget()
	// The rename comes after the commit: a crash between the two leaves the
	// config in the store and the file in place, which the board reports as
	// a leftover config.toml, never a board on the defaults.
	if rename {
		if err := os.Rename(path, filepath.Join(dir, file.RenamedTo)); err != nil {
			logging.Warn("config imported, but config.toml could not be renamed; it is no longer read", "path", path, "err", err)
		}
	}
	report := plan.Report(file.Name, file.RenamedTo)
	report += "\nThe store as it was before the import is snapshot " + imp.Snapshot +
		"; `gate-inbox db rollback " + imp.Snapshot + "` returns to it and puts the file back. docs/configuration.md has more.\n"
	if err := os.WriteFile(filepath.Join(dir, imp.Report), []byte(report), 0o600); err != nil {
		logging.Warn("config imported, but its report could not be written", "path", imp.Report, "err", err)
	}
	logging.Info("config imported into the store", "file", path, "kept", len(plan.Kept), "left_out", len(plan.Dropped), "report", imp.Report)
	return imp, true, nil
}

// newestImported is the most recent file an import renamed in dir, or ""
// for none.
func newestImported(dir string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, ConfigFileName+importedSuffix+"*"))
	if err != nil || len(matches) == 0 {
		return "", err
	}
	// The stamp sorts as it reads, so the last name is the newest.
	slices.Sort(matches)
	return matches[len(matches)-1], nil
}

// LeftoverConfig is a config.toml beside a store that already holds the
// operator's config: one hand-written or restored from a backup after the
// import, or the template an older build still running writes when it finds
// config.toml gone. The board does not read it, rather than merge it
// silently over what the store holds; `gate-inbox config import` takes it.
func LeftoverConfig(dir string) (string, bool) {
	path := filepath.Join(dir, ConfigFileName)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	return path, true
}

// holdsOnlyDefaults reports whether the config file at path sets nothing the
// defaults do not, as the template an older build writes does. Importing such
// a file would only take back every setting the operator changed, so the
// board does not ask them to. A file that does not read or would not import
// holds something.
func holdsOnlyDefaults(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if string(data) == config.DefaultText() {
		return true
	}
	plan, err := config.PlanImport(path, data)
	return err == nil && len(plan.Overrides) == 0
}

// replaceableConfig reports whether the operator's config may be written to
// path: nothing is there, or a regular file of nothing but defaults.
func replaceableConfig(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && info.Mode().IsRegular() && holdsOnlyDefaults(path)
}

// ConfigStatus is what `gate-inbox config status` reports.
type ConfigStatus struct {
	Revision  config.Revision
	Overrides int
	Imports   []ConfigImport
	// Leftover is a config.toml the board is not reading, "" for none.
	Leftover string
	// LeftoverDefaults is a Leftover that sets nothing but defaults.
	LeftoverDefaults bool
	// Pending is the file the board's next start imports, read as it is
	// until then; "" once the store holds the config.
	Pending string
}

// ConfigStatus reads the store's config state for dir.
func (s *Store) ConfigStatus(dir string) (ConfigStatus, error) {
	revision, configured, err := s.ConfigRevision()
	if err != nil {
		return ConfigStatus{}, err
	}
	overrides, err := s.ConfigOverrideList()
	if err != nil {
		return ConfigStatus{}, err
	}
	imports, err := s.ConfigImports()
	if err != nil {
		return ConfigStatus{}, err
	}
	status := ConfigStatus{Revision: revision, Overrides: len(overrides), Imports: imports}
	if leftover, ok := LeftoverConfig(dir); ok && configured {
		status.Leftover = leftover
		status.LeftoverDefaults = holdsOnlyDefaults(leftover)
	}
	if !configured {
		status.Pending = pendingConfig(dir)
	}
	return status, nil
}

// ImportedName reports whether name is a file an import renamed.
func ImportedName(name string) bool {
	return strings.HasPrefix(name, ConfigFileName+importedSuffix)
}

// configMigration is the version of the migration that made the config
// tables, found by name so a renumbering cannot leave it stale.
func configMigration() int64 {
	for _, migration := range Migrations() {
		if strings.HasSuffix(migration.Name, "_config_overrides.sql") {
			return migration.Version
		}
	}
	return 0
}

// importsIn reads db's config imports, none for a database from before the
// config tables.
func importsIn(ctx context.Context, db *sql.DB) []ConfigImport {
	st := &Store{db: db}
	imports, err := st.ConfigImports()
	if err != nil {
		return nil
	}
	return imports
}

// restoreImportedFiles puts back each file an import renamed that the
// database no longer records: a rollback to a snapshot from before the
// import returns the directory to how it was too, so an older board that
// reads config.toml finds the operator's file rather than writing a default
// one. A file is only moved back to a free name, or over a file of nothing
// but defaults: the template an older build wrote once the file was gone.
func restoreImportedFiles(dir string, before, after []ConfigImport) []string {
	kept := map[int64]bool{}
	for _, imp := range after {
		kept[imp.At.UnixNano()] = true
	}
	var restored []string
	for _, imp := range before {
		if kept[imp.At.UnixNano()] {
			continue
		}
		for _, file := range imp.Files {
			if file.RenamedTo == file.Name || file.Name == "" || file.RenamedTo == "" ||
				filepath.Base(file.Name) != file.Name || filepath.Base(file.RenamedTo) != file.RenamedTo {
				continue
			}
			from, to := filepath.Join(dir, file.RenamedTo), filepath.Join(dir, file.Name)
			if !replaceableConfig(to) {
				logging.Warn("rollback: an imported config file was not put back over an existing one", "file", to, "kept", from)
				continue
			}
			if err := os.Rename(from, to); err != nil {
				logging.Warn("rollback: an imported config file could not be put back", "file", from, "err", err)
				continue
			}
			restored = append(restored, file.Name)
		}
	}
	return restored
}

// writeBackConfig hands the operator's config back to a config.toml before
// the config tables are stepped down, for the older build that reads it.
// The file is written so that build resolves the same config; an existing
// config.toml is left alone and the config written beside it instead,
// unless it holds nothing but defaults. It returns the file written, ""
// when the store held no config.
func writeBackConfig(dir string, st *Store, now time.Time) (string, error) {
	overrides, _, err := st.ConfigOverrides()
	if err != nil {
		return "", err
	}
	_, configured, err := st.ConfigRevision()
	if err != nil || !configured {
		return "", err
	}
	text, err := config.LegacyTOML(overrides)
	if err != nil {
		return "", fmt.Errorf("write the config back to a config.toml: %w", err)
	}
	header := "# The board's config, written back from its store when the store was stepped\n" +
		"# down below the config tables on " + now.UTC().Format(time.RFC3339) + ".\n" +
		"# Only settings that differ from the defaults are here.\n\n"
	path := filepath.Join(dir, ConfigFileName)
	if !replaceableConfig(path) {
		path = filepath.Join(dir, ConfigFileName+".from-store-"+now.UTC().Format(importStamp))
	}
	if err := os.WriteFile(path, []byte(header+text), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// LeftoverConfigIn is LeftoverConfig for the directory st lives in, and
// only once st holds the config: before that, config.toml is the config. A
// file that sets nothing but defaults is not reported: the board warns about
// a file whose settings it is ignoring, not an older build's template.
func (s *Store) LeftoverConfigIn() (string, bool) {
	if _, configured, err := s.ConfigRevision(); err != nil || !configured {
		return "", false
	}
	path, ok := LeftoverConfig(filepath.Dir(s.path))
	if !ok || holdsOnlyDefaults(path) {
		return "", false
	}
	return path, true
}

// CurrentConfigOverrides are the operator's settings for dir as the board
// reads them: the store's overrides, or before the board's first start has
// imported a config.toml, what the import will keep of it.
func (s *Store) CurrentConfigOverrides(dir string) (config.Overrides, error) {
	if _, configured, err := s.ConfigRevision(); err != nil || configured {
		o, _, err := s.ConfigOverrides()
		return o, err
	}
	path := pendingConfig(dir)
	if path == "" {
		return config.Overrides{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	plan, err := config.PlanImport(path, data)
	return plan.Overrides, err
}

// HasBoardConfig reports whether dir holds a board's config at all, in its
// store or in a config.toml, without creating either.
func HasBoardConfig(dir string) bool {
	for _, name := range []string{"state.db", ConfigFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}
