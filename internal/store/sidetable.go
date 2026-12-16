package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/pressly/goose/v3/database"
)

// Builds from before compatibility was recorded (#1240) read goose's
// version table and nothing else: one with a version above the newest they
// carry refuses the database outright, compatible or not. Those builds are
// every session's `gate-inbox mcp` that Claude Code started itself before the
// relay existed, and nothing ever restarts them, so a board that stamped a
// compatible migration in goose's table waited on them forever (2026-12-16:
// about 35 such servers kept the board from starting at all).
//
// So goose's table stays the chain those builds see. A migration that is
// compatible and newer than legacyHorizon is recorded in compatibleTable
// instead, which no such build reads: to them the database is still at
// legacyHorizon, a version they know, and the tables it added are ones they
// never name. A breaking migration is still stamped in goose's table, so
// they still refuse it, as they must. Newer builds read the two tables as one
// applied set (readSchemaState, and goose itself through splitStore).
const (
	// compatibleTable records the compatible migrations past legacyHorizon
	// that this database has applied, one row each.
	compatibleTable = "gate_inbox_compatible_versions"

	// legacyHorizon is the newest migration that always goes in goose's
	// table. Builds from before #1224 carry up to 8. Those from #1224 up to
	// this change carry 9 too and read goose's table alone, so on a database
	// with 9 only in compatibleTable they try to apply it again and fail on
	// the table already there. 8 wins because it is what the long-lived
	// servers nothing restarts carry: a live build carrying 9 would already
	// have stamped 9 in goose's table, which leaves that database as it is,
	// and the builds since #1234 run behind a relay that moves them to the
	// installed binary. Never lower it: databases already record the
	// versions above it in compatibleTable.
	legacyHorizon int64 = 8
)

// stampedInVersionTable is whether the migration at version is recorded in
// goose's table, where builds from before #1240 see it, rather than in
// compatibleTable.
func stampedInVersionTable(version int64) bool {
	return version <= legacyHorizon || !compatibleVersion(version)
}

// readCompatibleVersions is every version compatibleTable records, oldest
// first; none when the table does not exist.
func readCompatibleVersions(ctx context.Context, q querier) ([]int64, error) {
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, compatibleTable).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT version_id FROM `+compatibleTable+` ORDER BY version_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var versions []int64
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

// splitStore is goose's record of applied migrations spread over its own
// version table and compatibleTable: Insert puts each version where
// stampedInVersionTable says, and every read sees both, so goose's Up,
// DownTo and its check for skipped migrations work on the one applied set.
type splitStore struct {
	database.Store // goose's own SQLite store, on versionTable
}

func newSplitStore() (*splitStore, error) {
	versions, err := database.NewStore(database.DialectSQLite3, versionTable)
	if err != nil {
		return nil, err
	}
	return &splitStore{Store: versions}, nil
}

// TableExists is goose's optional check for its own version table.
func (s *splitStore) TableExists(ctx context.Context, db database.DBTxConn) (bool, error) {
	if exists, ok := s.Store.(interface {
		TableExists(context.Context, database.DBTxConn) (bool, error)
	}); ok {
		return exists.TableExists(ctx, db)
	}
	return false, errors.ErrUnsupported
}

// Insert records version. A compatible one past legacyHorizon goes in
// compatibleTable, created with the first; it runs in the migration's own
// transaction, so the row lands exactly when the migration does.
func (s *splitStore) Insert(ctx context.Context, db database.DBTxConn, req database.InsertRequest) error {
	if req.Version == 0 || stampedInVersionTable(req.Version) {
		return s.Store.Insert(ctx, db, req)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+compatibleTable+` (
		version_id INTEGER PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create %s: %w", compatibleTable, err)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO `+compatibleTable+` (version_id, applied_at) VALUES (?, CAST(strftime('%s', 'now') AS INTEGER))`, req.Version)
	return err
}

// Delete unrecords version from whichever table holds it. compatibleTable
// goes once its last row does, so stepping down past every version it held
// leaves the schema exactly as a build from before it had it.
func (s *splitStore) Delete(ctx context.Context, db database.DBTxConn, version int64) error {
	side, err := readCompatibleVersions(ctx, db)
	if err != nil {
		return err
	}
	if !slices.Contains(side, version) {
		return s.Store.Delete(ctx, db, version)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM `+compatibleTable+` WHERE version_id = ?`, version); err != nil {
		return err
	}
	if len(side) == 1 {
		if _, err := db.ExecContext(ctx, `DROP TABLE `+compatibleTable); err != nil {
			return err
		}
	}
	// A database stamped in goose's table before compatibleTable existed
	// may hold the version there as well.
	return s.Store.Delete(ctx, db, version)
}

func (s *splitStore) GetMigration(ctx context.Context, db database.DBTxConn, version int64) (*database.GetMigrationResult, error) {
	result, err := s.Store.GetMigration(ctx, db, version)
	if err == nil || !errors.Is(err, database.ErrVersionNotFound) {
		return result, err
	}
	side, sideErr := readCompatibleVersions(ctx, db)
	if sideErr != nil {
		return nil, sideErr
	}
	if slices.Contains(side, version) {
		return &database.GetMigrationResult{IsApplied: true}, nil
	}
	return nil, err
}

func (s *splitStore) GetLatestVersion(ctx context.Context, db database.DBTxConn) (int64, error) {
	latest, err := s.Store.GetLatestVersion(ctx, db)
	if err != nil && !errors.Is(err, database.ErrVersionNotFound) {
		return 0, err
	}
	side, sideErr := readCompatibleVersions(ctx, db)
	if sideErr != nil {
		return 0, sideErr
	}
	if len(side) == 0 {
		return latest, err
	}
	return max(latest, side[len(side)-1]), nil
}

// ListMigrations is both tables' versions, newest first, which is the order
// goose's DownTo walks.
func (s *splitStore) ListMigrations(ctx context.Context, db database.DBTxConn) ([]*database.ListMigrationsResult, error) {
	listed, err := s.Store.ListMigrations(ctx, db)
	if err != nil {
		return nil, err
	}
	side, err := readCompatibleVersions(ctx, db)
	if err != nil {
		return nil, err
	}
	seen := make(map[int64]bool, len(listed)+len(side))
	out := make([]*database.ListMigrationsResult, 0, len(listed)+len(side))
	for _, result := range listed {
		if !seen[result.Version] {
			seen[result.Version] = true
			out = append(out, result)
		}
	}
	for _, version := range side {
		if !seen[version] {
			seen[version] = true
			out = append(out, &database.ListMigrationsResult{Version: version, IsApplied: true})
		}
	}
	slices.SortStableFunc(out, func(a, b *database.ListMigrationsResult) int { return cmp.Compare(b.Version, a.Version) })
	return out, nil
}
