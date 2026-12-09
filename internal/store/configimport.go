package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
}

func openConfigSource(dir string) (config.Source, error) {
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, err
	}
	return &configSource{dir: dir, store: st}, nil
}

func (c *configSource) Name() string { return c.store.path }

func (c *configSource) Close() error { return c.store.Close() }

// Revision is the store's revision, after importing the directory's
// config.toml if the store holds no config yet: the first load of a build
// that keeps config in the store moves the operator's file in, whichever
// process makes it.
func (c *configSource) Revision() (config.Revision, error) {
	revision, configured, err := c.store.ConfigRevision()
	if err != nil || configured {
		return revision, err
	}
	if _, imported, err := c.store.ImportConfigDir(c.dir, time.Now()); err != nil || !imported {
		return revision, err
	}
	revision, _, err = c.store.ConfigRevision()
	return revision, err
}

func (c *configSource) Overrides() (config.Overrides, config.Revision, error) {
	return c.store.ConfigOverrides()
}

// ImportConfigDir moves the config file in dir into a store that holds no
// config yet, and reports whether it did. It is the one-time move each
// operator's board makes on its first start of a build that keeps config in
// the store:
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
	path := filepath.Join(dir, ConfigFileName)
	data, err := os.ReadFile(path)
	rename := err == nil
	if errors.Is(err, os.ErrNotExist) {
		path, err = newestImported(dir)
		if path == "" || err != nil {
			return ConfigImport{}, false, err
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return ConfigImport{}, false, err
	}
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
	snapshot, err := takeSnapshot(context.Background(), s.db, s.path, s.schemaVersion())
	if err != nil {
		return ConfigImport{}, false, fmt.Errorf("snapshot %s before importing %s: %w", s.path, path, err)
	}
	stamp := now.UTC().Format(importStamp)
	imp := ConfigImport{At: now, Snapshot: filepath.Base(snapshot), Report: "config-import-" + stamp + ".txt"}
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
	// The rename comes after the commit: a crash between the two leaves the
	// config in the store and the file in place, which the board reports as
	// a leftover config.toml, never a board on the defaults.
	if rename {
		if err := os.Rename(path, filepath.Join(dir, file.RenamedTo)); err != nil {
			logging.Warn("config imported, but config.toml could not be renamed; it is no longer read", "path", path, "err", err)
		}
	}
	report := plan.Report(file.Name, file.RenamedTo)
	if snapshot != "" {
		report += "\nThe store as it was before the import is snapshot " + imp.Snapshot + "; docs/configuration.md says how to roll back.\n"
	}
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
// import. The board does not read it, and says so, rather than merge it
// silently over what the store holds; `gate-inbox config import` takes it.
func LeftoverConfig(dir string) (string, bool) {
	path := filepath.Join(dir, ConfigFileName)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	return path, true
}

// ConfigStatus is what `gate-inbox config status` reports.
type ConfigStatus struct {
	Revision  config.Revision
	Overrides int
	Imports   []ConfigImport
	// Leftover is a config.toml the board is not reading, "" for none.
	Leftover string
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
	}
	return status, nil
}

// ImportedName reports whether name is a file an import renamed.
func ImportedName(name string) bool {
	return strings.HasPrefix(name, ConfigFileName+importedSuffix)
}
