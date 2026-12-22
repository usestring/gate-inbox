package store

import "database/sql"

// InboxNewest is the id of the newest message ever queued, delivered or not:
// where a watch for new mail starts from.
func (s *Store) InboxNewest() (int64, error) {
	var newest int64
	err := s.queryRow(s.db, `SELECT COALESCE(MAX(id), 0) FROM session_inbox`).Scan(&newest)
	return newest, err
}

// InboxSince looks at the messages queued after the id after: newest is the
// highest of their ids (after itself when there are none), and waiting says
// whether any of them is still to be typed in. A message already delivered,
// dropped or superseded by the time it is seen is no reason for a pass.
//
// It walks the rowid range past after and nothing else, so a watch that
// calls it several times a second reads no row twice once it has moved on.
func (s *Store) InboxSince(after int64) (newest int64, waiting bool, err error) {
	var top, open sql.NullInt64
	err = s.queryRow(s.db, `
SELECT MAX(id),
       MAX(CASE WHEN delivered_at = 0 AND dropped_at = 0 AND superseded_by = 0 THEN id END)
  FROM session_inbox
 WHERE id > ?`, after).Scan(&top, &open)
	if err != nil {
		return after, false, err
	}
	if !top.Valid {
		return after, false, nil
	}
	return top.Int64, open.Valid, nil
}
