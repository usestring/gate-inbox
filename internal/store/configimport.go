package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
)

// ConfigFileName is the operator's config file as releases before the
// store kept it, and the one name an import reads.
const ConfigFileName = "config.toml"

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

// OpenConfigDir opens the store in dir, creating dir first. The config is
// read before anything else on a machine the board has never run on, and
// SQLite creates a missing file but not the directory it goes in.
func OpenConfigDir(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return Open(filepath.Join(dir, "state.db"))
}

func openConfigSource(dir string) (config.Source, error) {
	st, err := OpenConfigDir(dir)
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
// Until the board's first start imports it, the config is still config.toml,
// read as it is: every process reads the same config before the import as
// after, and none but the board imports. A session's MCP server on this
// build must never import a config.toml an older board -- after a rollback
// -- is still reading and changing.
func (c *configSource) Revision() (config.Revision, error) {
	revision, configured, err := scanConfigRevision(c.revision.QueryRow())
	if err != nil || configured {
		return revision, err
	}
	if file := configFile(c.dir); file != "" {
		return config.FileSource(file).Revision()
	}
	return revision, nil
}

func (c *configSource) Overrides() (config.Overrides, config.Revision, error) {
	return c.store.ConfigOverrides()
}

// configFile is dir's config.toml, "" when there is none. Before the store
// holds the config it is the config, and the file the board's next start
// imports; after, it is never read.
func configFile(dir string) string {
	path := filepath.Join(dir, ConfigFileName)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return ""
	}
	return path
}

// ImportConfigDir folds the config.toml in dir into a store that holds no
// config yet, and reports whether it did. It is the one-time move each
// operator's board makes on its first start of a build that keeps config in
// the store, and nothing else calls it but `gate-inbox config import`:
//
//   - Only the keys whose value differs from the defaults are stored, each
//     as an override with source "import"; see config.PlanImport, which
//     refuses an import that would change any setting the board resolves.
//   - It runs under the schema lock with a snapshot of the store taken just
//     before, so `gate-inbox db rollback` can return to the store as it was.
//   - The file stays where it is: a session's MCP server or hook started on
//     an older build goes on reading it until it restarts, and would run on
//     the defaults if it were gone. This build never reads it again. The
//     import records its hash, size and modification time, so a file
//     changed since is reported rather than silently ignored, and a report
//     beside it lists every key kept and every key left out.
func (s *Store) ImportConfigDir(dir string, now time.Time) (ConfigImport, bool, error) {
	if _, configured, err := s.ConfigRevision(); err != nil || configured {
		return ConfigImport{}, false, err
	}
	path := configFile(dir)
	if path == "" {
		return ConfigImport{}, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigImport{}, false, err
	}
	plan, err := config.PlanImport(path, data)
	if err != nil {
		return ConfigImport{}, false, err
	}
	file, err := recordFile(path, data)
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
	imp := ConfigImport{At: now, Snapshot: snapshot.Name, Report: "config-import-" + stamp + ".txt", Files: []ImportedFile{file}}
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
	report := plan.Report(file.Name)
	report += "\nThe store as it was before the import is snapshot " + imp.Snapshot +
		"; `gate-inbox db rollback " + imp.Snapshot + "` returns to it. docs/configuration.md has more.\n"
	if err := os.WriteFile(filepath.Join(dir, imp.Report), []byte(report), 0o600); err != nil {
		logging.Warn("config imported, but its report could not be written", "path", imp.Report, "err", err)
	}
	logging.Info("config imported into the store", "file", path, "kept", len(plan.Kept), "left_out", len(plan.Dropped), "report", imp.Report)
	return imp, true, nil
}

// recordFile is what an import records of the file at path, whose content
// is data.
func recordFile(path string, data []byte) (ImportedFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ImportedFile{}, err
	}
	sum := sha256.Sum256(data)
	return ImportedFile{Name: filepath.Base(path), SHA256: hex.EncodeToString(sum[:]),
		Size: int64(len(data)), ModTime: info.ModTime().UnixNano()}, nil
}

// importOf is the newest import of the file at path, when the file is still
// as that import read it: the copy kept for older builds, which the board
// neither reads nor warns about.
func importOf(path string, imports []ConfigImport) (ConfigImport, bool) {
	name := filepath.Base(path)
	for _, imp := range imports {
		for _, file := range imp.Files {
			if file.Name == name {
				return imp, sameFile(path, file)
			}
		}
	}
	return ConfigImport{}, false
}

// sameFile reports whether the file at path is the one recorded.
func sameFile(path string, file ImportedFile) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size || file.SHA256 == "" {
		return false
	}
	// The board looks every minute; an unchanged size and modification time
	// spares it reading the file each time.
	if info.ModTime().UnixNano() == file.ModTime {
		return true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == file.SHA256
}

// holdsOnlyDefaults reports whether the config file at path sets nothing the
// defaults do not, as the template an older build writes when it finds
// config.toml missing. Importing such a file would only take back every
// setting the operator changed, so the board does not ask them to. A file
// that does not read or would not import holds something.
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
	// Kept is the config.toml an import read, still as it was: left for the
	// older builds that read it, and not read by this one. "" for none.
	Kept string
	// Leftover is a config.toml changed since the import, or written after
	// it, which the board does not read; "" for none.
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
	if file := configFile(dir); file != "" {
		if _, kept := importOf(file, imports); !configured {
			status.Pending = file
		} else if kept {
			status.Kept = file
		} else {
			status.Leftover = file
			status.LeftoverDefaults = holdsOnlyDefaults(file)
		}
	}
	return status, nil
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

// writeBackConfig hands the operator's config back to a config.toml before
// the config tables are stepped down, for the older build that reads it,
// written so that build resolves the same config. It returns the file
// written, "" when there was nothing to write: the store held no config, or
// config.toml is still the file the import read and no change has been made
// since, so the older build reads the same settings from it as it is.
//
// The settings go to config.toml when nothing is there, when it sets nothing
// but defaults, or when it is the imported file grown stale, which is first
// kept as config.toml.before-down-<UTC time>. A config.toml changed since the
// import is the operator's own: it is left alone and the settings written
// beside it as config.toml.from-store-<UTC time>.
func writeBackConfig(dir string, st *Store, now time.Time) (string, error) {
	revision, configured, err := st.ConfigRevision()
	if err != nil || !configured {
		return "", err
	}
	overrides, _, err := st.ConfigOverrides()
	if err != nil {
		return "", err
	}
	imports, err := st.ConfigImports()
	if err != nil {
		return "", err
	}
	stamp := now.UTC().Format(importStamp)
	path := filepath.Join(dir, ConfigFileName)
	if imp, kept := importOf(path, imports); kept {
		if imp.Change == revision.Change {
			return "", nil
		}
		if err := os.Rename(path, path+".before-down-"+stamp); err != nil {
			return "", err
		}
	} else if !replaceableConfig(path) {
		path = filepath.Join(dir, ConfigFileName+".from-store-"+stamp)
	}
	text, err := config.LegacyTOML(overrides)
	if err != nil {
		return "", fmt.Errorf("write the config back to a config.toml: %w", err)
	}
	header := "# The board's config, written back from its store when the store was stepped\n" +
		"# down below the config tables on " + now.UTC().Format(time.RFC3339) + ".\n" +
		"# Only settings that differ from the defaults are here.\n\n"
	if err := os.WriteFile(path, []byte(header+text), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// LeftoverConfigIn is the config.toml beside st that the board is ignoring
// with settings in it, once st holds the config: before that, config.toml
// is the config. The file the import read, still as it was, is not
// reported, nor is one that sets nothing but defaults: the board warns
// about settings it is not reading, not an older build's copy or template.
func (s *Store) LeftoverConfigIn() (string, bool) {
	if _, configured, err := s.ConfigRevision(); err != nil || !configured {
		return "", false
	}
	path := configFile(filepath.Dir(s.path))
	if path == "" {
		return "", false
	}
	imports, err := s.ConfigImports()
	if err != nil {
		return "", false
	}
	if _, kept := importOf(path, imports); kept || holdsOnlyDefaults(path) {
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
	path := configFile(dir)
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
