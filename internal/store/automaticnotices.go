package store

import (
	"strings"
	"time"
)

const (
	ChildDialogSubject        = "child-dialog"
	ChildDialogClearedSubject = "child-dialog-cleared"
	deliveryFailureSubject    = "delivery-failure"
)

func TaskCompletionSubject(taskID string) string { return "task " + taskID + " finished" }

type AutomaticNotices struct {
	ChildDialogs     bool
	ChildRests       bool
	TaskCompletions  bool
	DeliveryFailures bool
}

func (s *Store) DiscardAutomaticNotices(at time.Time, discard AutomaticNotices) error {
	if discard == (AutomaticNotices{}) {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if discard.ChildRests {
		if _, err := tx.Exec("DELETE FROM child_rests"); err != nil {
			return err
		}
	}
	// Before delivery failures had a subject, the board queued them with a
	// recognizable body. Retire those too so an upgrade can honor the opt-out.
	stamp := encodeTime(at)
	if _, err := tx.Exec(`
UPDATE session_inbox
   SET delivered_at = ?, dropped_at = ?, drop_reason = 'automatic notice disabled'
 WHERE delivered_at = 0 AND claimed_at = 0
   AND (
     (? AND (subject = ? OR subject GLOB ?)
        AND instr(body, sender_name || ' (session ' || sender_id || ')') > 0)
     OR (? AND (subject = ? || sender_id OR subject = ? || sender_id)
           AND instr(body, sender_name || ' (session ' || sender_id || '), which you spawned, ') = 1)
     OR (? AND subject GLOB ?
           AND instr(body, 'Task ' || substr(subject, 6, 8) || ' you created is done: ') = 1)
     OR (? AND subject IN ('', ?)
           AND instr(body, sender_name || ' (session ' || sender_id || ') ended before your message') = 1
           AND instr(body, 'now read as dropped: ' || ? || '. If you still need ') > 0)
   )`, stamp, stamp,
		discard.ChildDialogs, ChildDialogSubject, ChildDialogClearedSubject+":*",
		discard.ChildRests, ChildRestSubject(""), QuietChildRestSubject(""),
		discard.TaskCompletions, TaskCompletionSubject(strings.Repeat("[0-9a-f]", 8)),
		discard.DeliveryFailures, deliveryFailureSubject, DropRecipientEnded,
	); err != nil {
		return err
	}
	return tx.Commit()
}
