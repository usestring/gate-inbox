package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// FollowUpSetting is the Experimental features switch for scheduled
// follow-ups. It ships off. Off, nothing offers to schedule one and
// ScheduleFollowUp refuses, but the board still fires or cancels a follow-up
// scheduled while it was on, so turning it off never strands a session that
// went to sleep expecting to be woken.
const FollowUpSetting = "experimental_follow_ups"

// ErrFollowUpsOff is ScheduleFollowUp's refusal while FollowUpSetting is off.
var ErrFollowUpsOff = errors.New("scheduled follow-ups are experimental: turn on Scheduled follow-ups in Settings → Experimental features")

// ErrFollowUpsUnavailable is the refusal on a database the board has not yet
// migrated to carry the follow_ups table.
var ErrFollowUpsUnavailable = errors.New("a session cannot schedule a follow-up until the board has upgraded its state database; restart the board to apply it")

// The kinds of follow-up. FollowUpTime waits for NotBefore alone; every
// other kind is a condition the board checks from NotBefore on, until it is
// met or Deadline passes.
const (
	FollowUpTime     = "time"
	FollowUpRun      = "run"
	FollowUpPRChecks = "pr_checks"
	FollowUpPRClosed = "pr_closed"
	FollowUpSession  = "session"
)

// FollowUpKinds is every kind, in the order the tools list them.
var FollowUpKinds = []string{FollowUpTime, FollowUpRun, FollowUpPRChecks, FollowUpPRClosed, FollowUpSession}

// The states a follow-up moves through. A row leaves pending exactly once.
const (
	FollowUpPending   = "pending"
	FollowUpFired     = "fired"
	FollowUpCancelled = "cancelled"
)

// FollowUpSubject is the inbox subject a fired follow-up's message carries.
const FollowUpSubject = "follow-up"

// MaxFollowUpChain is how many follow-ups in a row a session may schedule,
// each after the last one woke it, before it is refused. A session that has
// checked a dozen times and still has nothing to act on should tell the
// user, not keep waking itself.
const MaxFollowUpChain = 12

// followUpChainWindow is how soon after a follow-up fires the next one
// scheduled counts as a repeat of it rather than new work.
const followUpChainWindow = 24 * time.Hour

// FollowUp is one scheduled follow-up.
type FollowUp struct {
	ID        int64
	SessionID string
	// Note is what the session asked to be reminded to check.
	Note string
	Kind string
	// Target is what the condition is about: owner/repo#123 for a pull
	// request, owner/repo/runs/123 for an Actions run, a session id.
	Target string
	// NotBefore is the earliest the follow-up fires or its condition is
	// first checked.
	NotBefore time.Time
	// Deadline is when a condition that has not been met fires anyway,
	// saying so. Zero for a time follow-up.
	Deadline  time.Time
	State     string
	NextCheck time.Time
	Checks    int
	// Failures is how many checks in a row could not be made.
	Failures int
	// LastSeen is what the last successful check found, in plain words.
	LastSeen string
	// LastError is why the last check could not be made, empty when it was.
	LastError string
	// Outcome is what ended the follow-up: what fired it, or why it was
	// cancelled.
	Outcome string
	// Chain is how many follow-ups came right before this one, each
	// scheduled after the last woke the session.
	Chain int
	// Previous is what the follow-up before this one in the chain found.
	Previous  string
	CreatedAt time.Time
	EndedAt   time.Time
	MessageID int64
}

// Condition reports whether the follow-up waits on something besides the
// clock.
func (f FollowUp) Condition() bool { return f.Kind != FollowUpTime }

// FollowUpsEnabled reports whether the Scheduled follow-ups experiment is on.
func (s *Store) FollowUpsEnabled() bool {
	value, err := s.Setting(FollowUpSetting)
	return err == nil && value == "on"
}

// hasFollowUps is whether migration 00015 has created the follow_ups table.
// A board held by live older builds runs without it; see migrationRunsWithout.
func (s *Store) hasFollowUps() bool {
	if s.followUps.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'follow_ups'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.followUps.Store(true)
	return true
}

const followUpColumns = `id, session_id, note, kind, target, not_before, deadline, state, next_check,
	checks, failures, last_seen, last_error, outcome, chain, previous, created_at, ended_at, message_id`

func scanFollowUp(row interface{ Scan(dest ...any) error }) (FollowUp, error) {
	var f FollowUp
	var notBefore, deadline, next, created, ended int64
	err := row.Scan(&f.ID, &f.SessionID, &f.Note, &f.Kind, &f.Target, &notBefore, &deadline, &f.State, &next,
		&f.Checks, &f.Failures, &f.LastSeen, &f.LastError, &f.Outcome, &f.Chain, &f.Previous, &created, &ended, &f.MessageID)
	f.NotBefore, f.Deadline, f.NextCheck = decodeTime(notBefore), decodeTime(deadline), decodeTime(next)
	f.CreatedAt, f.EndedAt = decodeTime(created), decodeTime(ended)
	return f, err
}

// ScheduleFollowUp records f as its session's pending follow-up, replacing
// any it already had, and returns the row as stored. A follow-up scheduled
// soon after the session's last one fired continues that one's chain and
// carries what it found, so the next wake can say what the last check saw;
// past MaxFollowUpChain it is refused.
func (s *Store) ScheduleFollowUp(f FollowUp, now time.Time) (FollowUp, error) {
	if !s.FollowUpsEnabled() {
		return FollowUp{}, ErrFollowUpsOff
	}
	if !s.hasFollowUps() {
		return FollowUp{}, ErrFollowUpsUnavailable
	}
	if strings.TrimSpace(f.Note) == "" {
		return FollowUp{}, errors.New("a follow-up needs a note saying what to check when it fires")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return FollowUp{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRow(`SELECT 1 FROM sessions WHERE id = ? AND archived = 0`, f.SessionID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FollowUp{}, fmt.Errorf("session %s: %w", f.SessionID, ErrSessionGone)
		}
		return FollowUp{}, err
	}
	last, err := scanFollowUp(tx.QueryRow(`SELECT `+followUpColumns+` FROM follow_ups
		WHERE session_id = ? AND state = ? ORDER BY id DESC LIMIT 1`, f.SessionID, FollowUpFired))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return FollowUp{}, err
	case now.Sub(last.EndedAt) < followUpChainWindow:
		f.Chain, f.Previous = last.Chain+1, last.Outcome
	}
	if f.Chain >= MaxFollowUpChain {
		return FollowUp{}, fmt.Errorf("this would be follow-up %d in a row with nothing to act on; stop waking yourself and tell the user what you are still waiting for", f.Chain+1)
	}
	if _, err := tx.Exec(`UPDATE follow_ups SET state = ?, outcome = 'replaced by a newer follow-up', ended_at = ?
		WHERE session_id = ? AND state = ?`, FollowUpCancelled, encodeTime(now), f.SessionID, FollowUpPending); err != nil {
		return FollowUp{}, err
	}
	f.State, f.CreatedAt, f.NextCheck = FollowUpPending, now, f.NotBefore
	res, err := tx.Exec(`INSERT INTO follow_ups (session_id, note, kind, target, not_before, deadline, state,
		next_check, chain, previous, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.SessionID, f.Note, f.Kind, f.Target, encodeTime(f.NotBefore), encodeTime(f.Deadline), f.State,
		encodeTime(f.NextCheck), f.Chain, f.Previous, encodeTime(now))
	if err != nil {
		return FollowUp{}, err
	}
	if f.ID, err = res.LastInsertId(); err != nil {
		return FollowUp{}, err
	}
	return f, tx.Commit()
}

// PendingFollowUp is sessionID's pending follow-up, if it has one.
func (s *Store) PendingFollowUp(sessionID string) (FollowUp, bool, error) {
	if !s.hasFollowUps() {
		return FollowUp{}, false, nil
	}
	f, err := scanFollowUp(s.read().QueryRow(`SELECT `+followUpColumns+` FROM follow_ups
		WHERE session_id = ? AND state = ?`, sessionID, FollowUpPending))
	if errors.Is(err, sql.ErrNoRows) {
		return FollowUp{}, false, nil
	}
	return f, err == nil, err
}

// PendingFollowUps is every pending follow-up, soonest first.
func (s *Store) PendingFollowUps() ([]FollowUp, error) {
	if !s.hasFollowUps() {
		return nil, nil
	}
	rows, err := s.read().Query(`SELECT `+followUpColumns+` FROM follow_ups
		WHERE state = ? ORDER BY next_check, id`, FollowUpPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FollowUp
	for rows.Next() {
		f, err := scanFollowUp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// LastFollowUp is sessionID's newest follow-up in any state.
func (s *Store) LastFollowUp(sessionID string) (FollowUp, bool, error) {
	if !s.hasFollowUps() {
		return FollowUp{}, false, nil
	}
	f, err := scanFollowUp(s.read().QueryRow(`SELECT `+followUpColumns+` FROM follow_ups
		WHERE session_id = ? ORDER BY id DESC LIMIT 1`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return FollowUp{}, false, nil
	}
	return f, err == nil, err
}

// CancelFollowUp cancels sessionID's pending follow-up with reason and
// returns it; ok is false when there was none.
func (s *Store) CancelFollowUp(sessionID, reason string, now time.Time) (FollowUp, bool, error) {
	f, ok, err := s.PendingFollowUp(sessionID)
	if err != nil || !ok {
		return FollowUp{}, false, err
	}
	res, err := s.db.Exec(`UPDATE follow_ups SET state = ?, outcome = ?, ended_at = ? WHERE id = ? AND state = ?`,
		FollowUpCancelled, reason, encodeTime(now), f.ID, FollowUpPending)
	if err != nil {
		return FollowUp{}, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		// It fired or was replaced between the read and the write.
		return FollowUp{}, false, err
	}
	f.State, f.Outcome, f.EndedAt = FollowUpCancelled, reason, now
	return f, true, nil
}

// FollowUpCheck is the result of one look at a follow-up's condition that
// did not end it.
type FollowUpCheck struct {
	// Seen is what the look found; empty when it could not look.
	Seen string
	// Err is why it could not look.
	Err  string
	Next time.Time
}

// RecordFollowUpCheck stores a look that left the follow-up pending and when
// to look again. A failed look counts towards Failures and keeps the last
// thing a successful one saw; a successful one clears Failures.
func (s *Store) RecordFollowUpCheck(id int64, check FollowUpCheck) error {
	if check.Err != "" {
		_, err := s.db.Exec(`UPDATE follow_ups SET checks = checks + 1, failures = failures + 1, last_error = ?,
			next_check = ? WHERE id = ? AND state = ?`, check.Err, encodeTime(check.Next), id, FollowUpPending)
		return err
	}
	_, err := s.db.Exec(`UPDATE follow_ups SET checks = checks + 1, failures = 0, last_error = '', last_seen = ?,
		next_check = ? WHERE id = ? AND state = ?`, check.Seen, encodeTime(check.Next), id, FollowUpPending)
	return err
}

// RunFollowUpNow makes sessionID's pending follow-up due at once, so the
// board's next pass fires it whatever its condition says, giving reason as
// what fired it. A pending row's outcome is otherwise empty, which is how
// the pass tells it was asked for. It reports whether there was one.
func (s *Store) RunFollowUpNow(sessionID, reason string, now time.Time) (bool, error) {
	if !s.hasFollowUps() {
		return false, nil
	}
	if reason == "" {
		reason = "it was run early"
	}
	res, err := s.db.Exec(`UPDATE follow_ups SET not_before = ?1, next_check = ?1, outcome = ?2
		WHERE session_id = ?3 AND state = ?4`, encodeTime(now), reason, sessionID, FollowUpPending)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FireFollowUp ends follow-up id as fired with outcome and queues body in
// its session's inbox, in one transaction: a follow-up that another pass, or
// a cancel, already ended is left alone and fired is false, so it never
// fires twice, and a message the inbox refuses leaves it pending for the
// next pass.
func (s *Store) FireFollowUp(f FollowUp, outcome, body string, now time.Time) (fired bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE follow_ups SET state = ?, outcome = ?, ended_at = ? WHERE id = ? AND state = ?`,
		FollowUpFired, outcome, encodeTime(now), f.ID, FollowUpPending)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	limits := DefaultInboxLimits
	limits.DedupeWindow = 0
	id, _, err := s.enqueueSubject(tx, InboxMessage{
		SessionID: f.SessionID, SenderID: SystemSenderID, SenderName: "Gate Inbox follow-up",
		Subject: FollowUpSubject, Fingerprint: fmt.Sprintf("follow-up:%d", f.ID), Body: body, SentAt: now,
	}, limits)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE follow_ups SET message_id = ? WHERE id = ?`, id, f.ID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
