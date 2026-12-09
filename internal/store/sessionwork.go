package store

import (
	"database/sql"
	"errors"
	"time"
)

// Session work is what a session made that no forge or tracker answers for:
// a page it published, today. Pull requests and tickets are found by reading
// what the session said and then asking GitHub or Linear; a published page
// has nobody to ask, so whoever saw it published -- an extension's tool, or
// the board reading Claude Code's own Artifact tool -- writes it here, and
// the board reads it back on every refresh. Like session_prs, it is stored
// per session so a restart onto a new conversation keeps it.
//
// An item is keyed by who attached it (source), its kind and an id the
// source chose, so attaching the same id again -- a republish -- replaces
// the address and title rather than adding a second row.
//
// An item is filed under the session that published it and under every
// session tracking that one, because the session the operator watches is
// rarely the one that publishes: a manager hands the page to a child, and the
// child's row is archived minutes after it finishes. A pull request needs
// nothing like this, since the parent says the child's pull request's
// address and the board finds it there; a page is deliberately not read out
// of what a session merely said, so its parent never would. Each holder keeps
// its own copy, so archiving or deleting the child takes nothing off its
// parent.

// SessionWork is one item attached to a session.
type SessionWork struct {
	// Source is who attached it: an extension's id, or "" for the board.
	Source string
	Kind   string
	// ID is the source's own name for the item; attaching it again under the
	// same ID updates it.
	ID    string
	URL   string
	Title string
	// AttachedBy is the session that published it: the session it is filed
	// under, or one that session tracks. Empty for an item stored before
	// the board recorded it. AttachSessionWork sets it; a caller's value is
	// ignored.
	AttachedBy string
	// Publisher is AttachedBy's name, read back with the item, archived or
	// not; empty once that session is deleted. Ignored when attaching.
	Publisher string
	// FirstSeen is when it was first attached; UpdatedAt is the latest.
	FirstSeen time.Time
	UpdatedAt time.Time
}

// AttachSessionWork records items as sessionID's work, replacing the address
// and title of any a holder already has under the same source, kind and ID.
// Each item is filed under every one of workHolders, so the sessions tracking
// sessionID show it too, and a republish updates the one row each of them
// has. An item a holder already has exactly costs no write.
func (s *Store) AttachSessionWork(sessionID string, items []SessionWork, now time.Time) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	holders, err := workHolders(tx, sessionID)
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO session_work (session_id, source, kind, item_id, url, title, attached_by, first_seen, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, source, kind, item_id) DO UPDATE SET
			url = excluded.url, title = excluded.title, attached_by = excluded.attached_by, updated_at = excluded.updated_at
		WHERE url != excluded.url OR title != excluded.title OR attached_by != excluded.attached_by`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	at := now.UnixMilli()
	for _, item := range items {
		if item.Kind == "" || item.ID == "" || item.URL == "" {
			continue
		}
		for _, holder := range holders {
			if _, err := stmt.Exec(holder.id, item.Source, item.Kind, item.ID, item.URL, item.Title, holder.by, at, at); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// workHolder is a session an item is filed under, and which session it is
// shown as published by there.
type workHolder struct{ id, by string }

// workHolders is every session work attached for sessionID is filed under:
// sessionID itself; the session tracking it (TrackerOf), and the one tracking
// that, up to a session nobody tracks; and the session that replaced any of
// them, by a migration or a handoff, which carries on with its predecessor's
// work. When the publisher itself was replaced, its successor is named as the
// publisher there, so the page reads as the successor's own rather than as
// one its predecessor handed it. Only those: the caller cannot name a holder,
// so a session cannot file work under one it has nothing to do with. A
// detached spawn has no tracker, so its work stays its own. A session with no
// row is the holder of its own work and leads nowhere.
func workHolders(tx *sql.Tx, sessionID string) ([]workHolder, error) {
	holders := []workHolder{{id: sessionID, by: sessionID}}
	seen := map[string]bool{sessionID: true}
	add := func(id, by string) {
		if id != "" && !seen[id] {
			seen[id] = true
			holders = append(holders, workHolder{id: id, by: by})
		}
	}
	for i := 0; i < len(holders); i++ {
		at := holders[i]
		var sess Session
		err := tx.QueryRow(`SELECT parent_id, spawned_by, replaced_by FROM sessions WHERE id = ?`, at.id).
			Scan(&sess.ParentID, &sess.SpawnedBy, &sess.ReplacedBy)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		add(TrackerOf(sess), at.by)
		if successor := sess.ReplacedBy; successor != "" {
			by := at.by
			if by == at.id {
				by = successor
			}
			add(successor, by)
		}
	}
	return holders, nil
}

// SessionWorkItems is every item attached to a session, oldest first: what it
// published, and what the sessions it tracks published.
func (s *Store) SessionWorkItems(sessionID string) ([]SessionWork, error) {
	rows, err := s.read().Query(`SELECT w.source, w.kind, w.item_id, w.url, w.title, w.attached_by, COALESCE(s.name, ''), w.first_seen, w.updated_at
		FROM session_work w LEFT JOIN sessions s ON s.id = w.attached_by
		WHERE w.session_id = ? ORDER BY w.first_seen, w.source, w.kind, w.item_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []SessionWork
	for rows.Next() {
		var item SessionWork
		var first, updated int64
		if err := rows.Scan(&item.Source, &item.Kind, &item.ID, &item.URL, &item.Title, &item.AttachedBy, &item.Publisher, &first, &updated); err != nil {
			return nil, err
		}
		item.FirstSeen, item.UpdatedAt = time.UnixMilli(first), time.UnixMilli(updated)
		items = append(items, item)
	}
	return items, rows.Err()
}

func deleteSessionWork(tx *sql.Tx, sessionID string) error {
	_, err := tx.Exec(`DELETE FROM session_work WHERE session_id = ?`, sessionID)
	return err
}

// copySessionWork gives the row that takes fromID's place -- a migration's
// new row or a handoff's successor -- the work fromID holds, including what
// the sessions it tracked published; the source keeps its record, as with
// its pull requests. What fromID published itself is shown as toID's own.
func copySessionWork(tx *sql.Tx, fromID, toID string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO session_work (session_id, source, kind, item_id, url, title, attached_by, first_seen, updated_at)
		SELECT ?, source, kind, item_id, url, title, CASE attached_by WHEN ? THEN ? ELSE attached_by END, first_seen, updated_at
		FROM session_work WHERE session_id = ?`, toID, fromID, toID, fromID)
	return err
}
