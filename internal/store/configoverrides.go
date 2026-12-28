package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
)

// The operator's config lives in three tables (migrations/00003): the
// overrides themselves, keyed by dotted setting; every change to them, for
// history and revert; and a record of each config.toml imported. The config
// package resolves overrides into a Config; this file only keeps them.

// Where a config change came from, as history shows it.
const (
	ConfigSourceImport   = "import"
	ConfigSourceSet      = "set"
	ConfigSourceUnset    = "unset"
	ConfigSourceEdit     = "edit"
	ConfigSourceSettings = "settings"
	ConfigSourceRevert   = "revert"
)

// ConfigOverride is one stored override.
type ConfigOverride struct {
	Key       string
	Value     any
	Source    string
	UpdatedAt time.Time
}

// ConfigChange is one entry of the config's history: every override one
// command set, changed or removed, undone together by a revert.
type ConfigChange struct {
	ID     int64
	Source string
	At     time.Time
	Keys   []ConfigKeyChange
}

// ConfigKeyChange is one key of a change, its values as the store keeps
// them (JSON); an empty Old was unset before, an empty New unset by it.
type ConfigKeyChange struct {
	Key string
	Old string
	New string
}

// ConfigRevision is the config's current revision: the newest change's
// number and when it was made, zero before any. configured is whether the
// store holds the operator's config at all -- any change, or an import that
// found nothing to keep -- which decides whether a config.toml found in the
// directory is imported or reported as left over.
func (s *Store) ConfigRevision() (revision config.Revision, configured bool, err error) {
	return scanConfigRevision(s.queryRow(s.db, configRevisionQuery))
}

// configRevisionQuery reads the revision: two index seeks to the newest
// history row and one to any import.
const configRevisionQuery = `SELECT
	coalesce((SELECT change FROM config_history ORDER BY id DESC LIMIT 1), 0),
	coalesce((SELECT at FROM config_history ORDER BY id DESC LIMIT 1), 0),
	EXISTS (SELECT 1 FROM config_imports)`

func scanConfigRevision(row *sql.Row) (revision config.Revision, configured bool, err error) {
	var imports int64
	err = row.Scan(&revision.Change, &revision.Stamp, &imports)
	revision.Stored = revision.Change > 0 || imports > 0
	return revision, revision.Stored, err
}

// ConfigOverrides reads every stored override and the revision they are
// current at. The revision is read on both sides of the overrides and the
// read retried if it moved, rather than holding a transaction: BEGIN takes
// the write lock here (_txlock=immediate), and a read must not queue behind
// the poller's writes.
func (s *Store) ConfigOverrides() (config.Overrides, config.Revision, error) {
	for {
		before, _, err := s.ConfigRevision()
		if err != nil {
			return nil, config.Revision{}, err
		}
		overrides, err := readOverrides(s.db)
		if err != nil {
			return nil, config.Revision{}, err
		}
		after, _, err := s.ConfigRevision()
		if err != nil {
			return nil, config.Revision{}, err
		}
		if after != before {
			continue
		}
		values := config.Overrides{}
		for _, o := range overrides {
			values[o.Key] = o.Value
		}
		return values, after, nil
	}
}

// ConfigOverrideList is every stored override with where it came from,
// sorted by key.
func (s *Store) ConfigOverrideList() ([]ConfigOverride, error) {
	return readOverrides(s.db)
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func readOverrides(q queryer) ([]ConfigOverride, error) {
	rows, err := q.Query(`SELECT key, value, source, updated_at FROM config_overrides ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigOverride
	for rows.Next() {
		var (
			o    ConfigOverride
			text string
			at   int64
		)
		if err := rows.Scan(&o.Key, &text, &o.Source, &at); err != nil {
			return nil, err
		}
		value, err := config.DecodeValue(text)
		if err != nil {
			return nil, fmt.Errorf("config override %s: %w", o.Key, err)
		}
		o.Value, o.UpdatedAt = value, time.Unix(0, at)
		out = append(out, o)
	}
	return out, rows.Err()
}

// ErrConfigUnchanged is what ChangeConfig returns for a change that leaves
// every override as it was: nothing is recorded.
var ErrConfigUnchanged = errors.New("the config is already like that")

// ChangeConfig applies one change to the overrides atomically: edit gets
// the overrides as they stand and returns them as they should be, the
// result is checked with check (nil for none), which is also given the
// overrides as they stood so it can tell what the change touched, and the
// difference is written with one history entry under source. The whole runs
// in one write transaction, so two changes made at once cannot lose either.
func (s *Store) ChangeConfig(source string, edit func(config.Overrides) (config.Overrides, error), check func(before, after config.Overrides) error) (ConfigChange, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return ConfigChange{}, err
	}
	defer tx.Rollback()
	change, err := changeConfig(tx, source, time.Now(), edit, check)
	if err != nil {
		return ConfigChange{}, err
	}
	defer config.Forget()
	return change, tx.Commit()
}

func changeConfig(tx *sql.Tx, source string, now time.Time, edit func(config.Overrides) (config.Overrides, error), check func(before, after config.Overrides) error) (ConfigChange, error) {
	current, err := readOverrides(tx)
	if err != nil {
		return ConfigChange{}, err
	}
	before := config.Overrides{}
	for _, o := range current {
		before[o.Key] = o.Value
	}
	after, err := edit(maps.Clone(before))
	if err != nil {
		return ConfigChange{}, err
	}
	canonical := config.Overrides{}
	for key, value := range after {
		name, err := config.CanonicalKey(key)
		if err != nil {
			return ConfigChange{}, err
		}
		canonical[name] = value
	}
	after = canonical
	var keys []ConfigKeyChange
	for _, key := range slices.Sorted(maps.Keys(mergedKeys(before, after))) {
		old, err := encodedOrEmpty(before, key)
		if err != nil {
			return ConfigChange{}, err
		}
		next, err := encodedOrEmpty(after, key)
		if err != nil {
			return ConfigChange{}, fmt.Errorf("%s: %w", key, err)
		}
		if old != next {
			keys = append(keys, ConfigKeyChange{Key: key, Old: old, New: next})
		}
	}
	if len(keys) == 0 {
		return ConfigChange{}, ErrConfigUnchanged
	}
	if check != nil {
		if err := check(before, after); err != nil {
			return ConfigChange{}, err
		}
	}
	var id int64
	if err := tx.QueryRow(`SELECT coalesce(max(change), 0) + 1 FROM config_history`).Scan(&id); err != nil {
		return ConfigChange{}, err
	}
	at := now.UnixNano()
	for _, k := range keys {
		if k.New == "" {
			if _, err := tx.Exec(`DELETE FROM config_overrides WHERE key = ?`, k.Key); err != nil {
				return ConfigChange{}, err
			}
		} else if _, err := tx.Exec(`INSERT INTO config_overrides (key, value, source, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, source = excluded.source, updated_at = excluded.updated_at`,
			k.Key, k.New, source, at); err != nil {
			return ConfigChange{}, err
		}
		if _, err := tx.Exec(`INSERT INTO config_history (change, key, old_value, new_value, source, at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, k.Key, nullIfEmpty(k.Old), nullIfEmpty(k.New), source, at); err != nil {
			return ConfigChange{}, err
		}
	}
	return ConfigChange{ID: id, Source: source, At: time.Unix(0, at), Keys: keys}, nil
}

func mergedKeys(a, b config.Overrides) map[string]bool {
	out := map[string]bool{}
	for key := range a {
		out[key] = true
	}
	for key := range b {
		out[key] = true
	}
	return out
}

func encodedOrEmpty(o config.Overrides, key string) (string, error) {
	value, ok := o[key]
	if !ok {
		return "", nil
	}
	return config.EncodeValue(value)
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ConfigHistory is the newest changes first, at most limit of them (0 for
// all).
func (s *Store) ConfigHistory(limit int) ([]ConfigChange, error) {
	query := `SELECT change, key, coalesce(old_value, ''), coalesce(new_value, ''), source, at
		FROM config_history WHERE change IN (SELECT DISTINCT change FROM config_history ORDER BY change DESC`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	query += `) ORDER BY change DESC, key`
	rows, err := s.query(s.db, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigChange
	for rows.Next() {
		var (
			id     int64
			k      ConfigKeyChange
			source string
			at     int64
		)
		if err := rows.Scan(&id, &k.Key, &k.Old, &k.New, &source, &at); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, ConfigChange{ID: id, Source: source, At: time.Unix(0, at)})
		}
		last := &out[len(out)-1]
		last.Keys = append(last.Keys, k)
	}
	return out, rows.Err()
}

// ConfigChangeConflict is a revert that would undo a later change to the
// same keys. Revert with force to undo it anyway.
type ConfigChangeConflict struct {
	Change int64
	Later  map[string]int64 // key -> the later change that set it
}

func (e *ConfigChangeConflict) Error() string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(e.Later)) {
		parts = append(parts, fmt.Sprintf("%s (change %d)", key, e.Later[key]))
	}
	return fmt.Sprintf("change %d: a later change set %s since; revert that first, or pass --force to put back what change %d replaced anyway",
		e.Change, strings.Join(parts, ", "), e.Change)
}

// RevertConfigChange puts every key change id touched back to the value it
// had before, as a new change of its own, so the revert can be reverted in
// turn. A key a later change has set since is a conflict unless force.
func (s *Store) RevertConfigChange(id int64, force bool, check func(before, after config.Overrides) error) (ConfigChange, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return ConfigChange{}, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT key, coalesce(old_value, ''), coalesce(new_value, '') FROM config_history WHERE change = ?`, id)
	if err != nil {
		return ConfigChange{}, err
	}
	var undo []ConfigKeyChange
	for rows.Next() {
		var k ConfigKeyChange
		if err := rows.Scan(&k.Key, &k.Old, &k.New); err != nil {
			rows.Close()
			return ConfigChange{}, err
		}
		undo = append(undo, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ConfigChange{}, err
	}
	if len(undo) == 0 {
		return ConfigChange{}, fmt.Errorf("no config change %d (gate-inbox config history lists them)", id)
	}
	later := map[string]int64{}
	for _, k := range undo {
		var newest int64
		if err := tx.QueryRow(`SELECT coalesce(max(change), 0) FROM config_history WHERE key = ? AND change > ?`, k.Key, id).Scan(&newest); err != nil {
			return ConfigChange{}, err
		}
		if newest > 0 {
			later[k.Key] = newest
		}
	}
	if len(later) > 0 && !force {
		return ConfigChange{}, &ConfigChangeConflict{Change: id, Later: later}
	}
	change, err := changeConfig(tx, fmt.Sprintf("%s %d", ConfigSourceRevert, id), time.Now(), func(o config.Overrides) (config.Overrides, error) {
		for _, k := range undo {
			if k.Old == "" {
				delete(o, k.Key)
				continue
			}
			value, err := config.DecodeValue(k.Old)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k.Key, err)
			}
			o[k.Key] = value
		}
		return o, nil
	}, check)
	if err != nil {
		return ConfigChange{}, err
	}
	defer config.Forget()
	return change, tx.Commit()
}

// ConfigImport is one config.toml folded into the overrides.
type ConfigImport struct {
	ID       int64
	At       time.Time
	Change   int64 // 0 when the file held nothing but defaults
	Files    []ImportedFile
	Report   string // the report's file name, in the config directory
	Snapshot string // the store as it was just before, to roll back to
}

// ImportedFile is one file an import read, as it was when read. The file
// stays where it is for the older builds still reading it; these let the
// board tell that copy from one changed since, which it warns about.
type ImportedFile struct {
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"` // Unix nanoseconds
}

// RecordConfigFile records the config file at path as imported into the
// config as it now stands, for `gate-inbox config import` of the board's own
// config.toml: the board stops warning about the file until it changes
// again.
func (s *Store) RecordConfigFile(path string, now time.Time) error {
	revision, _, err := s.ConfigRevision()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	file, err := recordFile(path, data)
	if err != nil {
		return err
	}
	files, err := json.Marshal([]ImportedFile{file})
	if err != nil {
		return err
	}
	_, err = s.exec(s.db, `INSERT INTO config_imports (at, change, files) VALUES (?, ?, ?)`, now.UnixNano(), revision.Change, string(files))
	return err
}

// ConfigImports lists every import, newest first.
func (s *Store) ConfigImports() ([]ConfigImport, error) {
	rows, err := s.query(s.db, `SELECT id, at, change, files, report, snapshot FROM config_imports ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigImport
	for rows.Next() {
		var (
			imp   ConfigImport
			at    int64
			files string
		)
		if err := rows.Scan(&imp.ID, &at, &imp.Change, &files, &imp.Report, &imp.Snapshot); err != nil {
			return nil, err
		}
		imp.At = time.Unix(0, at)
		if err := json.Unmarshal([]byte(files), &imp.Files); err != nil {
			return nil, fmt.Errorf("config import %d: %w", imp.ID, err)
		}
		out = append(out, imp)
	}
	return out, rows.Err()
}
