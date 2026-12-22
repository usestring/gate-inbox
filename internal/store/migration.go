package store

import (
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// migrationColumn is a session's migration link, empty when it has none, and
// migrationOpeningColumn the opening its migration was handed, as a JSON
// list. Both are columns of the row (migrations/*_session_migration_columns.sql);
// before that they were settings rows each listing looked up once per row,
// and older builds still read and write those rows.
const migrationColumn = `sessions.migration_link`
const migrationOpeningColumn = `COALESCE(NULLIF(sessions.migration_opening, ''), '[]')`

func Linked(a, b Session) bool {
	return a.MigrationID != "" && a.MigrationID == b.MigrationID && a.Group == b.Group && a.ParentID == b.ParentID
}

func migrationBlocks(sessions []Session) [][]Session {
	type key struct{ link, group, parent, single string }
	indices := make(map[key]int)
	var blocks [][]Session
	for _, sess := range sessions {
		k := key{link: sess.MigrationID, group: sess.Group, parent: sess.ParentID}
		if k.link == "" {
			k.single = sess.ID
		}
		i, ok := indices[k]
		if !ok {
			i = len(blocks)
			indices[k] = i
			blocks = append(blocks, nil)
		}
		blocks[i] = append(blocks[i], sess)
	}
	return blocks
}

func flattenMigrationBlocks(blocks [][]Session) []Session {
	var sessions []Session
	for _, block := range blocks {
		sessions = append(sessions, block...)
	}
	return sessions
}

// linkedOrder is the order migrationBlocks puts sessions in, as indices into
// sessions rather than copies of its rows: order holds the index of each row
// in turn, and lead the index of the first row of that row's block. Both are
// nil when no session is linked, where every block is one row and the order
// is the one given.
//
// Indices rather than rows because a session is about 600 bytes and every
// whole-board listing both orders and keys its rows.
func linkedOrder(sessions []Session) (order, lead []int) {
	// migrationBlocks also draws a repeated unlinked row up beside its first
	// appearance, keyed by its ID, so a board that lists a row twice (the
	// store never does; the UI guards against one in its tree) orders unlike
	// the linked-only walk below. Keep that case exact and take the cheap
	// path for every board with distinct IDs.
	anyLinked, repeated := false, false
	if len(sessions) > 1 {
		seen := make(map[string]struct{}, len(sessions))
		for _, sess := range sessions {
			anyLinked = anyLinked || sess.MigrationID != ""
			if _, ok := seen[sess.ID]; ok {
				repeated = true
			} else {
				seen[sess.ID] = struct{}{}
			}
		}
	} else if len(sessions) == 1 {
		anyLinked = sessions[0].MigrationID != ""
	}
	if !anyLinked && !repeated {
		return nil, nil
	}
	if repeated {
		type key struct{ link, group, parent, single string }
		blocks := make(map[key][]int, len(sessions))
		for i, sess := range sessions {
			k := key{link: sess.MigrationID, group: sess.Group, parent: sess.ParentID}
			if k.link == "" {
				k.single = sess.ID
			}
			blocks[k] = append(blocks[k], i)
		}
		order = make([]int, 0, len(sessions))
		lead = make([]int, 0, len(sessions))
		for i, sess := range sessions {
			k := key{link: sess.MigrationID, group: sess.Group, parent: sess.ParentID}
			if k.link == "" {
				k.single = sess.ID
			}
			block := blocks[k]
			if block[0] != i {
				continue
			}
			for _, j := range block {
				order, lead = append(order, j), append(lead, i)
			}
		}
		return order, lead
	}
	type key struct{ link, group, parent string }
	blocks := make(map[key][]int)
	for i, sess := range sessions {
		if sess.MigrationID == "" {
			continue
		}
		k := key{sess.MigrationID, sess.Group, sess.ParentID}
		blocks[k] = append(blocks[k], i)
	}
	order = make([]int, 0, len(sessions))
	lead = make([]int, 0, len(sessions))
	for i, sess := range sessions {
		if sess.MigrationID == "" {
			order, lead = append(order, i), append(lead, i)
			continue
		}
		// A block is drawn together where its first row falls.
		block := blocks[key{sess.MigrationID, sess.Group, sess.ParentID}]
		if block[0] != i {
			continue
		}
		for _, j := range block {
			order, lead = append(order, j), append(lead, i)
		}
	}
	return order, lead
}

// OrderLinkedSessions moves each session linked by a migration up beside the
// first of its block, leaving every other session where it is. The result
// is sessions itself when that moves nothing, so a caller that changes it
// changes sessions.
func OrderLinkedSessions(sessions []Session) []Session {
	order, _ := linkedOrder(sessions)
	if order == nil || slices.IsSorted(order) {
		return sessions
	}
	ordered := make([]Session, len(order))
	for i, j := range order {
		ordered[i] = sessions[j]
	}
	return ordered
}

func SwapLinkedSessions(sessions []Session, id, targetID string) ([]Session, error) {
	blocks := migrationBlocks(sessions)
	current, target := -1, -1
	for i, block := range blocks {
		for _, sess := range block {
			if sess.ID == id {
				current = i
			}
			if sess.ID == targetID {
				target = i
			}
		}
	}
	if current < 0 || target < 0 {
		return nil, fmt.Errorf("session order changed while reordering")
	}
	blocks[current], blocks[target] = blocks[target], blocks[current]
	return flattenMigrationBlocks(blocks), nil
}

// unlinkMigration takes a session being deleted out of its migration block.
// A link only ties sessions together, so when the delete leaves one session
// holding it, that session's link is cleared too.
func unlinkMigration(tx *sql.Tx, id string) error {
	var link string
	if err := tx.QueryRow(`SELECT COALESCE((SELECT migration_link FROM sessions WHERE id = ?), '')`, id).Scan(&link); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE sessions SET migration_link = '', migration_opening = '' WHERE id = ?`, id); err != nil {
		return err
	}
	if link == "" {
		return nil
	}
	_, err := tx.Exec(`UPDATE sessions SET migration_link = '' WHERE migration_link = ?
	 AND (SELECT COUNT(*) FROM sessions WHERE migration_link = ?) <= 1`, link, link)
	return err
}

// CompleteMigration files fromID away now that toID, the row a migration
// made of it, is up: toID takes over the sessions fromID spawned and drew
// under it and all messages queued for it that nothing has started
// delivering, gets a copy of the pull requests fromID opened and the pages it
// holds, and fromID is archived. Until this runs the source is left
// exactly as it was, so a migration that fails on the way loses nothing.
//
// One transaction, so no reader sees the children still filed under a
// retired source, which the child sweep reads as a spawner gone and files
// them away. Ending the source's pane is the caller's, after this commits.
func (s *Store) CompleteMigration(fromID, toID string) error {
	if fromID == "" || toID == "" || fromID == toID {
		return fmt.Errorf("a migration needs a new id distinct from %q", fromID)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var replaced string
	if err := tx.QueryRow(`SELECT replaced_by FROM sessions WHERE id = ?`, fromID).Scan(&replaced); err != nil {
		return err
	}
	if replaced == toID {
		return nil
	}
	if replaced != "" {
		return fmt.Errorf("session %s: %w", fromID, ErrAlreadyReplaced)
	}
	var available bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions WHERE id = ? AND archived = 0 AND status != 'dead' AND replaced_by = '')`, toID).Scan(&available); err != nil {
		return err
	}
	if !available {
		return ErrReplacementNotRunning
	}
	if err := adoptMigratedChildren(tx, fromID, toID); err != nil {
		return err
	}
	// Keep direct associations for older readers; lineage is the custody record.
	if err := copyOpenedPRs(tx, fromID, toID); err != nil {
		return err
	}
	if err := copySessionWork(tx, fromID, toID); err != nil {
		return err
	}
	if err := moveTaskClaims(tx, fromID, toID, time.Now()); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE sessions SET archived = 1, archived_at = ?, replaced_by = ? WHERE id = ?`, encodeTime(time.Now()), toID, fromID)
	if err != nil {
		return err
	}
	if err := requireRow(res, fromID); err != nil {
		return err
	}
	var parentID string
	if err := tx.QueryRow(`SELECT parent_id FROM sessions WHERE id = ?`, fromID).Scan(&parentID); err != nil {
		return err
	}
	if parentID != "" {
		if _, err := tx.Exec(`INSERT INTO child_archives (parent_id, done) VALUES (?, 1)
		 ON CONFLICT(parent_id) DO UPDATE SET done = done + 1`, parentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// adoptMigratedChildren hands what fromID tracks to toID, the row a
// migration just made of it: the sessions it spawned and drew under it, and
// all messages queued for it that nothing has started delivering. A
// detached spawn stays a record of who made it. A message already claimed is
// being typed into fromID and is left to finish there.
func adoptMigratedChildren(tx *sql.Tx, fromID, toID string) error {
	if _, err := tx.Exec(`UPDATE sessions SET spawned_by = ? WHERE spawned_by = ? AND parent_id != '' AND id != ?`, toID, fromID, toID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE sessions SET parent_id = ? WHERE parent_id = ? AND id != ?`, toID, fromID, toID); err != nil {
		return err
	}
	_, err := tx.Exec(`
UPDATE session_inbox SET session_id = ?
 WHERE session_id = ? AND delivered_at = 0 AND dropped_at = 0 AND claimed_at = 0`,
		toID, fromID)
	return err
}
