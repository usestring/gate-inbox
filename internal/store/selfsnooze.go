package store

import (
	"database/sql"
	"errors"
	"time"
)

// A self-snooze is a snooze a session set on itself, while it waits on
// something that needs nothing from the operator. It is told apart from the
// operator's own mute by the self_snooze_until column (migration 00014): the
// row's snooze is self-set while that column holds the same end as
// muted_until. Every other write of the mute gives muted_until a new value,
// including one from an older build that never names the column, so a mute
// set over a self-snooze is the setter's from then on without this column
// being cleared. This build clears it anyway, so two snoozes that happen to
// end at the same nanosecond are not mistaken for each other.
//
// A session may only replace or lift a snooze of its own, never a mute or
// snooze somebody else set on it. The board lifts a self-snooze the way it
// lifts any snooze, and also as soon as the operator hands the session
// something (SetOperatorAt), so their reply is not hidden from them.

// selfSnoozeHeld is the SQL condition under which a row's mute is a snooze
// it set on itself.
const selfSnoozeHeld = `(muted = 1 AND muted_until <> 0 AND self_snooze_until = muted_until)`

// ErrMutedByOther refuses a session's change to a mute that it did not set
// itself.
var ErrMutedByOther = errors.New("this session was muted by the user or another session, and only they can change that; it stays muted")

// ErrSelfSnoozeUnavailable refuses a self-snooze on a database that has not
// applied migration 00014 yet.
var ErrSelfSnoozeUnavailable = errors.New("a session cannot snooze itself until the board has upgraded its state database; restart the board to apply it")

// hasSelfSnooze is whether migration 00014 has given sessions its
// self_snooze_until column. A board held by live older builds runs without
// it until they exit, and sessions cannot snooze themselves meanwhile.
func (s *Store) hasSelfSnooze() bool {
	if s.selfSnooze.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM pragma_table_info('sessions') WHERE name = 'self_snooze_until'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.selfSnooze.Store(true)
	return true
}

// SelfSnoozed reports whether the session's mute is a snooze it set on
// itself. It is false for an unmuted row, for every mute somebody else set,
// and on a database without the column.
func (s *Store) SelfSnoozed(id string) (bool, error) {
	if !s.hasSelfSnooze() {
		return false, nil
	}
	var held bool
	err := s.read().QueryRow(`SELECT `+selfSnoozeHeld+` FROM sessions WHERE id = ?`, id).Scan(&held)
	return held, err
}

// SetSelfSnoozed snoozes a session until until on its own say-so. It sets,
// extends or shortens a snooze only on a row that is unmuted or already
// holds a snooze of its own, in one statement, so a mute the operator set
// a moment earlier is never overwritten; that refusal is ErrMutedByOther. It
// refuses while the Timed snooze experiment is off, as SetSnoozed does.
func (s *Store) SetSelfSnoozed(id string, until time.Time) error {
	if until.IsZero() {
		return errors.New("a snooze needs a time to end at")
	}
	if !s.SnoozeEnabled() {
		return ErrSnoozeOff
	}
	if !s.hasSelfSnooze() {
		return ErrSelfSnoozeUnavailable
	}
	end := encodeTime(until)
	res, err := s.exec(s.db, `UPDATE sessions SET muted = 1, muted_until = ?1, self_snooze_until = ?1
		WHERE id = ?2 AND (muted = 0 OR `+selfSnoozeHeld+`)`, end, id)
	if err != nil {
		return err
	}
	return s.selfWriteResult(res, id)
}

// LiftSelfSnooze unmutes a session that holds a snooze of its own. An
// unmuted row is left as it is and is no error; a mute somebody else set is
// left in place and refused with ErrMutedByOther.
func (s *Store) LiftSelfSnooze(id string) error {
	if !s.hasSelfSnooze() {
		sess, err := s.GetAny(id)
		if err != nil {
			return err
		}
		if sess.Muted {
			return ErrMutedByOther
		}
		return nil
	}
	res, err := s.exec(s.db, `UPDATE sessions SET muted = 0, muted_until = 0, self_snooze_until = 0
		WHERE id = ? AND (muted = 0 OR `+selfSnoozeHeld+`)`, id)
	if err != nil {
		return err
	}
	return s.selfWriteResult(res, id)
}

// selfWriteResult tells a self-write that matched no row apart: the row is
// gone, or somebody else's mute held it back.
func (s *Store) selfWriteResult(res sql.Result, id string) error {
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	var muted bool
	err := s.read().QueryRow(`SELECT muted <> 0 FROM sessions WHERE id = ?`, id).Scan(&muted)
	if errors.Is(err, sql.ErrNoRows) {
		return requireRow(res, id)
	}
	if err != nil {
		return err
	}
	return ErrMutedByOther
}
