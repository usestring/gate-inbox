package store

import (
	"database/sql"
	"errors"
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
)

// ChildRest is an observed outcome waiting for the spawner's inbox to take it.
type ChildRest struct {
	ParentID  string
	ChildName string
	Body      string
	Quiet     bool
}

func saveChildRest(tx *sql.Tx, childID string, rest ChildRest) error {
	// Like a queued notice, an unqueued rest is superseded by the next
	// one. A background rest inherits an earlier notice's wake when both
	// belong to the same parent.
	_, err := tx.Exec(`
INSERT INTO child_rests (child_id, parent_id, child_name, body, quiet)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (child_id) DO UPDATE SET
	parent_id = excluded.parent_id, child_name = excluded.child_name, body = excluded.body,
	quiet = excluded.quiet AND (child_rests.parent_id != excluded.parent_id OR child_rests.quiet)`,
		childID, rest.ParentID, rest.ChildName, rest.Body, rest.Quiet)
	return err
}

// RelayChildRests tries each deferred notice. The inbox's limits and
// supersession still apply, and a full recipient leaves its notice for a
// later pass without blocking notices for other recipients.
func (s *Store) RelayChildRests(at time.Time, coalesce bool) error {
	rows, err := s.query(s.read(), `SELECT child_id FROM child_rests ORDER BY rowid`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var children []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		children = append(children, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range children {
		if err := s.relayChildRest(id, at, coalesce); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) relayChildRest(childID string, at time.Time, coalesce bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	msg := InboxMessage{SenderID: childID, SentAt: at, Subject: ChildRestSubject(childID)}
	var quiet, parentActive, parentDead bool
	err = tx.QueryRow(`
SELECT r.parent_id, r.child_name, r.body, r.quiet, COALESCE(p.archived = 0, 0), COALESCE(p.status = ?, 0)
  FROM child_rests r LEFT JOIN sessions p ON p.id = r.parent_id
 WHERE r.child_id = ?`, status.Dead, childID).
		Scan(&msg.SessionID, &msg.SenderName, &msg.Body, &quiet, &parentActive, &parentDead)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// A parent can be dead until the board revives it after a restart.
	if parentActive && parentDead {
		return nil
	}
	var inboxID int64
	if parentActive {
		inboxID, err = s.queueChildRest(tx, msg, quiet, coalesce)
		switch {
		case errors.Is(err, ErrInboxFull), errors.Is(err, ErrInboxRateLimited), errors.Is(err, ErrInboxPairLimited):
			return nil
		case err != nil:
			return err
		}
	}
	// Keep the insert and removal atomic so a restart can neither lose the
	// notice nor enqueue it a second time.
	if _, err := tx.Exec(`DELETE FROM child_rests WHERE child_id = ?`, childID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if inboxID != 0 {
		logging.Info("relayed a child's rest to its parent", "session", childID, "parent", msg.SessionID)
	}
	return nil
}

func (s *Store) queueChildRest(tx *sql.Tx, msg InboxMessage, quiet, coalesce bool) (int64, error) {
	quietSubject := QuietChildRestSubject(msg.SenderID)
	if quiet {
		// A background rest usually rides along with the next message.
		// If this child already has a loud notice queued, replace it
		// without taking away the wake already owed to its parent.
		loud, err := inboxPending(tx, msg.SessionID, msg.SenderID, msg.Subject)
		if err != nil {
			return 0, err
		}
		if !loud {
			if !coalesce {
				return 0, nil
			}
			msg.Subject = quietSubject
		}
	} else if _, err := withdrawInbox(tx, msg.SessionID, msg.SenderID, quietSubject, msg.SentAt); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`SAVEPOINT child_rest_enqueue`); err != nil {
		return 0, err
	}
	msg.Fingerprint = textfmt.Fingerprint(msg.Body)
	// No fingerprint window. A rest notice says the same words every turn,
	// so the window took each turn end within ten minutes of the last for a
	// repeat and dropped it, though the parent had read the first and sent
	// the turn that produced the second: on 2026-12-15, 54 of 64 turn ends
	// no parent heard about fell in that window. A rest is saved once per
	// transition, and the subject already folds rests the parent has not
	// been shown yet into the newest, so the window had nothing left to do
	// but lose real ones.
	limits := DefaultInboxLimits
	limits.DedupeWindow = 0
	id, _, err := s.enqueueSubject(tx, msg, limits)
	if errors.Is(err, ErrInboxDuplicate) {
		// The inbox already has this news. Keep any notice that the
		// refused insert would have superseded, then consume the rest.
		_, err = tx.Exec(`ROLLBACK TO child_rest_enqueue`)
	}
	return id, err
}
