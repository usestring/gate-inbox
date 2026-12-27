package store

import (
	"database/sql"
	"errors"
)

// idleCompactionPrefix keys, per session, the newest idle compaction the
// board has claimed a continuation for. The value is the transcript entry's
// uuid, so a compaction is continued once however often the board restarts.
// It lives in settings, as limit recovery does, so it needs no migration.
const idleCompactionPrefix = "idle-compaction:"

// IdleCompactionClaimed is the compaction id the board last claimed a
// continuation for in this session, empty for none.
func (s *Store) IdleCompactionClaimed(sessID string) (string, error) {
	var value string
	err := s.queryRow(s.read(), `SELECT value FROM settings WHERE key = ?`, idleCompactionPrefix+sessID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// CompareIdleCompaction moves the session's claim from previous to next, and
// reports whether it did. The claim is written before the paste goes out,
// for the reason CompareLimitRecovery gives: a crash between the two cannot
// prove whether the Enter landed, so nothing may send it again. A next of ""
// gives a claim back, which only a paste that typed nothing does. A claim on
// an archived or missing row is refused.
func (s *Store) CompareIdleCompaction(sessID, previous, next string) (bool, error) {
	key := idleCompactionPrefix + sessID
	if next == "" {
		result, err := s.exec(s.db, `DELETE FROM settings WHERE key = ? AND value = ?`, key, previous)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		return n > 0, err
	}
	result, err := s.exec(s.db, `INSERT INTO settings (key, value)
		SELECT ?, ? WHERE EXISTS (SELECT 1 FROM sessions WHERE id = ? AND archived = 0)
		AND ((? = '' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = ?))
			OR EXISTS (SELECT 1 FROM settings WHERE key = ? AND value = ?))
		ON CONFLICT(key) DO UPDATE SET value = excluded.value WHERE settings.value = ?`,
		key, next, sessID, previous, key, key, previous, previous)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}
