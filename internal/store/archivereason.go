package store

import (
	"database/sql"
	"errors"
	"strings"
)

// RecordArchiveReason notes why ids were archived. Only rows archived now are
// noted, each against its current archived_at, so the reason belongs to this
// archive and no later one. Call it after the archive commits.
func (s *Store) RecordArchiveReason(ids []string, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(ids) == 0 || reason == "" || !s.hasArchiveReasons() {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(`INSERT INTO archive_reasons (session_id, reason, archived_at)
			SELECT id, ?, archived_at FROM sessions WHERE id = ? AND archived = 1
			ON CONFLICT(session_id) DO UPDATE SET reason = excluded.reason, archived_at = excluded.archived_at`,
			reason, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ArchiveReasons is the reason for every archived session that has one for
// its current archive.
func (s *Store) ArchiveReasons() (map[string]string, error) {
	if !s.hasArchiveReasons() {
		return map[string]string{}, nil
	}
	rows, err := s.query(s.read(), `SELECT r.session_id, r.reason FROM archive_reasons r
		JOIN sessions s ON s.id = r.session_id
		WHERE s.archived = 1 AND s.archived_at = r.archived_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reasons := map[string]string{}
	for rows.Next() {
		var id, reason string
		if err := rows.Scan(&id, &reason); err != nil {
			return nil, err
		}
		reasons[id] = reason
	}
	return reasons, rows.Err()
}

// ArchiveReason is ArchiveReasons for one session, "" when it has none.
func (s *Store) ArchiveReason(id string) (string, error) {
	if !s.hasArchiveReasons() {
		return "", nil
	}
	var reason string
	err := s.read().QueryRow(`SELECT r.reason FROM archive_reasons r
		JOIN sessions s ON s.id = r.session_id
		WHERE r.session_id = ? AND s.archived = 1 AND s.archived_at = r.archived_at`, id).Scan(&reason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return reason, nil
}

// hasArchiveReasons is whether migration 00009 has made the archive_reasons
// table. It may wait (see migrationRunsWithout): a database left behind it
// saves and shows no archive reasons, and everything else works. Once seen,
// the table is taken to stay, so a store long past the migration asks once.
func (s *Store) hasArchiveReasons() bool {
	if s.archiveReasons.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'archive_reasons'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.archiveReasons.Store(true)
	return true
}
