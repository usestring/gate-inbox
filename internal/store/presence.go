package store

import (
	"time"
)

// SavePresence records a stretch of operator activity that began at started
// and has lasted until ended, replacing what an earlier call said about the
// same stretch. A stretch is saved while it is still open, so a board that
// stops mid-stretch leaves it recorded up to its last save.
func (s *Store) SavePresence(started, ended time.Time, source string) error {
	if !s.hasPresence() {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO operator_presence (started_at, ended_at, source) VALUES (?, ?, ?)
		ON CONFLICT(started_at) DO UPDATE SET ended_at = excluded.ended_at, source = excluded.source`,
		encodeTime(started), encodeTime(ended), source)
	return err
}

// DialogUp opens a dialog view for session id, up since at, unless one is
// already open for it. The tool and agent conversation are copied from the
// session row as it is now.
func (s *Store) DialogUp(id string, at time.Time) error {
	if !s.hasPresence() {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO dialog_views (session_id, tool, agent_session_id, up_at)
		SELECT id, tool, agent_session_id, ? FROM sessions
		WHERE id = ? AND NOT EXISTS (SELECT 1 FROM dialog_views WHERE session_id = ? AND answered_at IS NULL)`,
		encodeTime(at), id, id)
	return err
}

// DialogViewed notes that the operator looked at session id's open dialog at
// at, if it is the first look.
func (s *Store) DialogViewed(id string, at time.Time) error {
	if !s.hasPresence() {
		return nil
	}
	_, err := s.db.Exec(`UPDATE dialog_views SET first_viewed_at = ?
		WHERE session_id = ? AND answered_at IS NULL AND first_viewed_at IS NULL`, encodeTime(at), id)
	return err
}

// DialogCleared closes session id's open dialog view at at: it was answered,
// dismissed, or the session moved on.
func (s *Store) DialogCleared(id string, at time.Time) error {
	if !s.hasPresence() {
		return nil
	}
	_, err := s.db.Exec(`UPDATE dialog_views SET answered_at = ?
		WHERE session_id = ? AND answered_at IS NULL`, encodeTime(at), id)
	return err
}

// OpenDialogs is each session with a dialog view still unanswered, and
// whether it has been looked at. A board that stopped with dialogs up leaves
// them here for the next one to close.
func (s *Store) OpenDialogs() (map[string]bool, error) {
	open := map[string]bool{}
	if !s.hasPresence() {
		return open, nil
	}
	rows, err := s.read().Query(`SELECT session_id, first_viewed_at IS NOT NULL FROM dialog_views WHERE answered_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seen bool
		if err := rows.Scan(&id, &seen); err != nil {
			return nil, err
		}
		open[id] = seen
	}
	return open, rows.Err()
}

// hasPresence is whether migration 00010 has made the operator_presence and
// dialog_views tables. It may wait (see migrationRunsWithout): a database
// left behind it records neither, and everything else works.
func (s *Store) hasPresence() bool {
	if s.presence.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'dialog_views'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.presence.Store(true)
	return true
}
