// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/tracing"
)

// HumanSenderID marks a message the operator typed at a shell, so it is
// delivered as the operator's own words rather than fenced as another
// agent's.
//
// The fence is what tells a worker that text arriving at its prompt is not
// its user speaking, and every queued message got one -- including a person's
// own `send` from a terminal, which arrives under whatever session id their
// shell happens to carry. Workers refused those as injection attempts. This is
// how the queue carries the distinction the TUI's own typing path never had
// to make.
//
// It is not a session id and cannot collide with one: ids are hex.
const HumanSenderID = "human"

// RelayedHumanSenderID marks the operator's words forwarded on their behalf
// by an extension, which already recorded them when it forwarded them. It is delivered as the operator's own
// words, like HumanSenderID, but its delivery is not reported to board
// extensions as the operator's input a second time: a stale relayed line
// must not answer a question raised after it was sent.
const RelayedHumanSenderID = "human/relayed"

// FromOperator reports whether a message sent as senderID is the operator's
// own words, typed at a shell or relayed, and so delivered unfenced.
func FromOperator(senderID string) bool {
	return senderID == HumanSenderID || senderID == RelayedHumanSenderID
}

// extensionSenderPrefix starts the sender id of a message a board extension
// queued. Like HumanSenderID it cannot collide with a session id, and it
// gives each extension a rate and dedupe budget of its own.
const extensionSenderPrefix = "extension/"

// ExtensionSenderID is the sender id a message from extension id is queued
// under.
func ExtensionSenderID(id string) string { return extensionSenderPrefix + id }

// ExtensionSender is the extension a message was queued by, if a board
// extension queued it.
func ExtensionSender(senderID string) (string, bool) {
	return strings.CutPrefix(senderID, extensionSenderPrefix)
}

// operatorVoicedPrefix starts the sender id of a message a board extension
// queued in the operator's own voice. It is delivered as HumanSenderID's are,
// with no fence, but queued under a sender of its own: the extension keeps its
// own rate and dedupe budget, and a subject it labels can only ever retire its
// own earlier message, never one the operator typed.
const operatorVoicedPrefix = HumanSenderID + "/"

// OperatorVoicedSenderID is the sender id a message extension id queues as
// the operator's own words is queued under.
func OperatorVoicedSenderID(id string) string {
	return operatorVoicedPrefix + extensionSenderPrefix + id
}

// SpeaksAsOperator reports whether a message from senderID is delivered as
// the operator's own words: typed by the operator or relayed for them (see
// FromOperator), or queued in the operator's voice by a compiled-in
// extension.
func SpeaksAsOperator(senderID string) bool {
	return FromOperator(senderID) || OperatorVoiced(senderID)
}

// OperatorVoiced reports whether a message from senderID was queued in the
// operator's voice by an extension rather than typed or relayed by them.
func OperatorVoiced(senderID string) bool {
	return strings.HasPrefix(senderID, operatorVoicedPrefix)
}

// SystemSenderID marks a notice Gate Inbox itself queued for a session, such
// as a warning that the session's processes are holding the machine's CPU or
// memory. It is delivered fenced, under a band that names the board rather
// than an agent, and it names nobody to reply to. Like HumanSenderID it is not
// a session id and cannot collide with one.
const SystemSenderID = "gate-inbox"

// FromSystem reports whether a message was queued by the board itself.
func FromSystem(senderID string) bool { return senderID == SystemSenderID }

// InboxMessage is one agent-to-agent message waiting to be typed into a
// session's prompt. It rides its own table rather than PendingInputs
// because a launch prompt and a message need different delivery gates,
// and because a per-row claim survives a concurrent append from the MCP
// process, which the pending-input blob compare-and-set does not.
type InboxMessage struct {
	ID          int64
	SessionID   string
	SenderID    string
	SenderName  string
	Body        string
	Fingerprint string
	// Subject names what a message is about, so a later one on the same
	// subject replaces the earlier one still waiting instead of stacking
	// behind it. Empty means the message stands on its own, which is every
	// message the caller did not label.
	Subject     string
	SentAt      time.Time
	ClaimedAt   time.Time
	DeliveredAt time.Time
	DroppedAt   time.Time
	// DropReason is set when the board, not a failed paste, retired the
	// message: DropRecipientEnded for one whose recipient ended first.
	DropReason   string
	ReadAt       time.Time
	SupersededBy int64
	// Interrupt asks for the recipient's running turn to be stopped before
	// the message is typed, so it is read now rather than after the step in
	// hand. Never at the cost of a dialog: one on screen holds it like any
	// other message.
	Interrupt bool
	// ReplacesQueue, with Interrupt, retires everything the sender still has
	// queued for the recipient, whatever its subject. Set only on a session's
	// own send: a board relay sent in a child's name (a dialog notice) must
	// not take that child's queued report with it. Not stored.
	ReplacesQueue bool
	// InReplyToMessageID names the delivered message this recipient is
	// explicitly replying to. ReadAt is the older, sender-wide heuristic.
	InReplyToMessageID int64
}

// InboxLimits stop two agents talking each other into an infinite loop.
type InboxLimits struct {
	QueueCap     int
	RateCap      int
	RateWindow   time.Duration
	DedupeWindow time.Duration
	PairCap      int
	PairWindow   time.Duration
}

var DefaultInboxLimits = InboxLimits{
	QueueCap:     20,
	RateCap:      5,
	RateWindow:   time.Minute,
	DedupeWindow: 10 * time.Minute,
	PairCap:      8,
	PairWindow:   10 * time.Minute,
}

// PollerHeartbeatKey is stamped by the manager while it polls. A session
// tool reads it to tell a sender whether a manager is running to deliver
// what it queues.
const PollerHeartbeatKey = "poller_heartbeat"

// ConfirmLaunchesKey is the board setting for the launch Approval a
// top-level agent puts to its user before it launches on a voiced turn.
// "off" lets agents launch nested sessions without asking; anything else,
// unset included, keeps the question.
const ConfirmLaunchesKey = "confirm_launches"

// ConfirmLaunches reports whether a top-level agent must confirm its
// launches. An unreadable store confirms, so a failure never drops the gate.
func (s *Store) ConfirmLaunches() bool {
	chosen, err := s.Setting(ConfirmLaunchesKey)
	return err != nil || chosen != "off"
}

// PiAutoModeKey is the board setting for pi's auto mode (package piauto):
// "off" asks on every call the rules leave undecided; anything else, unset
// included, lets the JEV classifier allow one.
const PiAutoModeKey = "pi_auto_mode"

// PiAutoMode reports whether pi's auto mode is on. An unreadable store reads
// off, so a failure asks rather than allows.
func (s *Store) PiAutoMode() bool {
	chosen, err := s.Setting(PiAutoModeKey)
	return err == nil && chosen != "off"
}

// PiSkipPermissionsKey is the board setting that skips permissions for every
// pi session, as a session launched with them skipped does (package pigate):
// "on" skips them; anything else, unset included, keeps them.
const PiSkipPermissionsKey = "pi_skip_permissions"

// PiSkipPermissions reports whether every pi session skips its permissions.
// An unreadable store reads off, so a failure keeps the checks.
func (s *Store) PiSkipPermissions() bool {
	chosen, err := s.Setting(PiSkipPermissionsKey)
	return err == nil && chosen == "on"
}

const (
	// PollerHeartbeatPeriod is how often the manager restamps that row.
	PollerHeartbeatPeriod = 10 * time.Second
	// PollerHeartbeatStale is when a stamp stops meaning a manager is home:
	// one period, plus room for a poll that ran long.
	PollerHeartbeatStale = 30 * time.Second
)

// ManagerAwake reports whether a manager stamped the heartbeat recently
// enough to still be polling. Queued messages only move while it runs.
func (s *Store) ManagerAwake(now time.Time, pollInterval time.Duration) (bool, error) {
	raw, err := s.Setting(PollerHeartbeatKey)
	if err != nil || raw == "" {
		return false, err
	}
	stamp, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return false, fmt.Errorf("poller heartbeat %q is not a timestamp: %w", raw, err)
	}
	return now.Sub(time.Unix(0, stamp)) < max(3*pollInterval, PollerHeartbeatStale), nil
}

var (
	ErrInboxFull        = errors.New("the recipient's queue is full; wait for it to read what is already queued")
	ErrInboxRateLimited = errors.New("too many messages to this session in the last minute")
	ErrInboxDuplicate   = errors.New("an identical message is already queued or was just sent")
	ErrInboxPairLimited = errors.New("these two sessions have exchanged too many messages recently; wait before sending again")
	ErrInvalidReplyTo   = errors.New("in_reply_to_message_id must name a delivered message from the session you are replying to")
)

// Enqueue appends one message, retiring whatever the sender still has
// waiting on the same subject, or everything it still has waiting for a
// ReplacesQueue interrupt, and reports how many that was. Every limit
// rides the INSERT itself, so a second process cannot slip past a check that
// ran as its own statement.
func (s *Store) Enqueue(msg InboxMessage, limits InboxLimits) (int64, int, error) {
	if !tracing.Enabled() {
		return s.enqueue(msg, limits)
	}
	start := time.Now()
	id, superseded, err := s.enqueue(msg, limits)
	recordOp("store.Enqueue", start, err, true, tracing.Attr{Key: "superseded", Value: superseded})
	return id, superseded, err
}

// enqueue runs the insert and, for a subject, the supersession around it in
// one transaction. The order is retire-then-insert because the queue cap
// counts undelivered rows: a correction to a recipient already holding
// twenty would otherwise be refused by the very messages it replaces. A
// refused insert rolls the retirement back with it, so a sender never loses
// the instruction it already had queued to a send that did not land.
func (s *Store) enqueue(msg InboxMessage, limits InboxLimits) (int64, int, error) {
	if msg.Subject == "" && !msg.replacesQueue() {
		id, err := s.insertMessage(s.db, msg, limits)
		return id, 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	id, superseded, err := s.enqueueSubject(tx, msg, limits)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return id, superseded, nil
}

// enqueueSubject lets a caller commit related state alongside a subject's
// inbox insert. A refused insert must roll back the supersession.
func (s *Store) enqueueSubject(tx *sql.Tx, msg InboxMessage, limits InboxLimits) (int64, int, error) {
	// Claimed messages are left alone: a claim means a paste is on its way
	// to the pane, so retiring one would tell its sender it was replaced by
	// a message the recipient is about to read anyway.
	//
	// A sender's interrupt retires everything it still has queued for the
	// recipient, whatever the subject. It goes in ahead of the queue (see
	// headMessagesQuery), so an older message left behind it would be typed
	// in after it: on 2026-12-01 a parent's "audit priorities" and its later
	// "stop and wrap up" (interrupt) to one child were both still queued two
	// hours on, and the audit would have restarted the work the stop ended.
	res, err := tx.Exec(`
UPDATE session_inbox SET delivered_at = ?, superseded_by = -1
 WHERE session_id = ? AND sender_id = ? AND (subject = ? OR ?)
   AND delivered_at = 0 AND claimed_at = 0`,
		encodeTime(msg.SentAt), msg.SessionID, msg.SenderID, msg.Subject, msg.replacesQueue())
	if err != nil {
		return 0, 0, err
	}
	superseded, err := res.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	id, err := s.insertMessage(tx, msg, limits)
	if err != nil {
		return 0, 0, err
	}
	if _, err := tx.Exec(`
UPDATE session_inbox SET superseded_by = ?
 WHERE session_id = ? AND sender_id = ? AND superseded_by = -1`,
		id, msg.SessionID, msg.SenderID); err != nil {
		return 0, 0, err
	}
	return id, int(superseded), nil
}

func (msg InboxMessage) replacesQueue() bool { return msg.Interrupt && msg.ReplacesQueue }

// execer is the db handle an insert runs on, so the same statement serves a
// bare append and the transaction a supersession needs around it.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// pairCap is the back-and-forth limit a message is held to. The operator's
// own words are exempt: the cap exists to break two agents answering each
// other in a loop, not to stop a person steering one. So is a parent and its
// child, drawn under it or spawned by it: a coordinator driving its children
// and their finished notices are the traffic the board exists to carry. So is
// a board extension: it is compiled into the board rather than an agent, so
// nothing a session sends it can draw it into a loop, and its rate cap per
// recipient still bounds it.
func pairCap(db execer, msg InboxMessage, limits InboxLimits) (int, error) {
	if _, extension := ExtensionSender(msg.SenderID); limits.PairCap < 1 || extension || SpeaksAsOperator(msg.SenderID) {
		return 0, nil
	}
	var related int
	if err := db.QueryRow(`
SELECT EXISTS (
  SELECT 1 FROM sessions
   WHERE (id = ? AND (parent_id = ? OR spawned_by = ?))
      OR (id = ? AND (parent_id = ? OR spawned_by = ?))
)`,
		msg.SessionID, msg.SenderID, msg.SenderID,
		msg.SenderID, msg.SessionID, msg.SessionID).Scan(&related); err != nil {
		return 0, err
	}
	if related != 0 {
		return 0, nil
	}
	return limits.PairCap, nil
}

// replyToExists reverses the addressing of the outgoing reply. A queued,
// dropped or superseded message cannot have been read by its recipient.
const replyToExists = `EXISTS (
	SELECT 1 FROM session_inbox
	 WHERE id = ? AND session_id = ? AND sender_id = ?
	   AND delivered_at != 0 AND dropped_at = 0 AND superseded_by = 0
)`

// CheckReplyTo lets the send reject a bad link before waking the target.
// The insert checks it again in the write, since the inbox can be pruned.
func (s *Store) CheckReplyTo(id int64, from, to string) error {
	return checkReplyTo(s.db, id, from, to)
}

func checkReplyTo(db execer, id int64, from, to string) error {
	var valid bool
	if err := db.QueryRow(`SELECT `+replyToExists, id, from, to).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrInvalidReplyTo
	}
	return nil
}

func (s *Store) insertMessage(db execer, msg InboxMessage, limits InboxLimits) (int64, error) {
	sentAt := encodeTime(msg.SentAt)
	rateFrom := encodeTime(msg.SentAt.Add(-limits.RateWindow))
	dedupeFrom := encodeTime(msg.SentAt.Add(-limits.DedupeWindow))
	pairFrom := encodeTime(msg.SentAt.Add(-limits.PairWindow))
	pairLimit, err := pairCap(db, msg, limits)
	if err != nil {
		return 0, err
	}
	res, err := db.Exec(`
INSERT INTO session_inbox (session_id, sender_id, sender_name, body, fingerprint, subject, interrupt, sent_at, in_reply_to_message_id)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
WHERE (? = 0 OR `+replyToExists+`)
  AND (SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND delivered_at = 0) < ?
  AND (SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND sender_id = ? AND sent_at >= ?) < ?
  AND NOT EXISTS (
    SELECT 1 FROM session_inbox
     WHERE session_id = ? AND sender_id = ? AND fingerprint = ? AND sent_at >= ?
  )
  AND (? < 1 OR (
    SELECT COUNT(*) FROM session_inbox
     WHERE sent_at >= ?
       AND ((session_id = ? AND sender_id = ?) OR (session_id = ? AND sender_id = ?))
  ) < ?)`,
		msg.SessionID, msg.SenderID, msg.SenderName, msg.Body, msg.Fingerprint, msg.Subject, msg.Interrupt, sentAt, msg.InReplyToMessageID,
		msg.InReplyToMessageID, msg.InReplyToMessageID, msg.SenderID, msg.SessionID,
		msg.SessionID, limits.QueueCap,
		msg.SessionID, msg.SenderID, rateFrom, limits.RateCap,
		msg.SessionID, msg.SenderID, msg.Fingerprint, dedupeFrom,
		pairLimit, pairFrom, msg.SessionID, msg.SenderID, msg.SenderID, msg.SessionID, pairLimit)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected == 0 {
		return 0, s.rejectedEnqueue(db, msg, limits)
	}
	return res.LastInsertId()
}

// rejectedEnqueue names which guard turned the message away, so the
// sender learns whether to wait, slow down, or stop repeating itself.
func (s *Store) rejectedEnqueue(db execer, msg InboxMessage, limits InboxLimits) error {
	if msg.InReplyToMessageID != 0 {
		if err := checkReplyTo(db, msg.InReplyToMessageID, msg.SenderID, msg.SessionID); err != nil {
			return err
		}
	}
	var queued, recent, duplicate int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND delivered_at = 0`,
		msg.SessionID).Scan(&queued); err != nil {
		return err
	}
	if queued >= limits.QueueCap {
		return ErrInboxFull
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND sender_id = ? AND sent_at >= ?`,
		msg.SessionID, msg.SenderID, encodeTime(msg.SentAt.Add(-limits.RateWindow))).Scan(&recent); err != nil {
		return err
	}
	if recent >= limits.RateCap {
		return ErrInboxRateLimited
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND sender_id = ? AND fingerprint = ? AND sent_at >= ?`,
		msg.SessionID, msg.SenderID, msg.Fingerprint, encodeTime(msg.SentAt.Add(-limits.DedupeWindow))).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate > 0 {
		return ErrInboxDuplicate
	}
	pairLimit, err := pairCap(db, msg, limits)
	if err != nil {
		return err
	}
	if pairLimit > 0 {
		var pair int
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM session_inbox
			  WHERE sent_at >= ?
			    AND ((session_id = ? AND sender_id = ?) OR (session_id = ? AND sender_id = ?))`,
			encodeTime(msg.SentAt.Add(-limits.PairWindow)),
			msg.SessionID, msg.SenderID, msg.SenderID, msg.SessionID).Scan(&pair); err != nil {
			return err
		}
		if pair >= pairLimit {
			return ErrInboxPairLimited
		}
	}
	return errors.New("message was not queued")
}

// HeadMessages returns the oldest undelivered message for every session that
// has one, keyed by session id.
//
// One query rather than one per session. The poll pass asked HeadMessage for
// each row on the board every two seconds, and the store holds a single
// connection, so those thirty round trips did not merely cost their own time:
// they occupied the connection a keypress needed to write through, which is
// how pressing a key came to wait on the pass.
//
// Group the pending rows first so SQLite finds one head per session in a
// single scan. Quiet rests may join a delivery but cannot start one.
//
// An interrupt is the head ahead of older messages, so its keys stop the
// running turn however long the queue in front of it is. Taken in order, it
// waited behind whatever held the head: 8 of 22 interrupts sent in the week
// to 2026-12-02 sat behind older messages, for 1 to 123 minutes. A claimed
// message stays the head while its paste is out, since typing over a paste
// in flight would join the two in one prompt.
func (s *Store) HeadMessages() (map[string]InboxMessage, error) {
	if !tracing.Enabled() {
		return s.headMessages()
	}
	start := time.Now()
	heads, err := s.headMessages()
	recordOp("store.HeadMessages", start, err, false, tracing.Attr{Key: "rows", Value: len(heads)})
	return heads, err
}

const headMessagesQuery = `
SELECT m.session_id, m.id, m.sender_id, m.sender_name, m.body, m.fingerprint, m.subject, m.interrupt, m.sent_at, m.claimed_at
  FROM (SELECT session_id,
               COALESCE(MIN(CASE WHEN claimed_at != 0 THEN id END),
                        MIN(CASE WHEN interrupt != 0 THEN id END), MIN(id)) AS id
          FROM session_inbox
         WHERE delivered_at = 0 AND substr(subject, 1, ?) != ?
         GROUP BY session_id) AS head
  JOIN session_inbox AS m ON m.id = head.id`

func (s *Store) headMessages() (map[string]InboxMessage, error) {
	rows, err := s.query(s.read(), headMessagesQuery, len(quietRestPrefix), quietRestPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	heads := map[string]InboxMessage{}
	for rows.Next() {
		var msg InboxMessage
		var sentAt, claimedAt int64
		if err := rows.Scan(&msg.SessionID, &msg.ID, &msg.SenderID, &msg.SenderName,
			&msg.Body, &msg.Fingerprint, &msg.Subject, &msg.Interrupt, &sentAt, &claimedAt); err != nil {
			return nil, err
		}
		msg.SentAt = decodeTime(sentAt)
		msg.ClaimedAt = decodeTime(claimedAt)
		heads[msg.SessionID] = msg
	}
	return heads, rows.Err()
}

// QueuedMessages is what is still waiting for sessionID, oldest first, at
// most limit of it. The poller reads it only for a session it is about to
// type into, to put everything queued behind the head into the same turn.
func (s *Store) QueuedMessages(sessionID string, limit int) ([]InboxMessage, error) {
	if sessionID == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := s.query(s.read(), `
SELECT id, sender_id, sender_name, body, fingerprint, subject, interrupt, sent_at, claimed_at
  FROM session_inbox
 WHERE session_id = ? AND delivered_at = 0
 ORDER BY id LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InboxMessage
	for rows.Next() {
		msg := InboxMessage{SessionID: sessionID}
		var sentAt, claimedAt int64
		if err := rows.Scan(&msg.ID, &msg.SenderID, &msg.SenderName, &msg.Body, &msg.Fingerprint,
			&msg.Subject, &msg.Interrupt, &sentAt, &claimedAt); err != nil {
			return nil, err
		}
		msg.SentAt = decodeTime(sentAt)
		msg.ClaimedAt = decodeTime(claimedAt)
		out = append(out, msg)
	}
	return out, rows.Err()
}

// HeadMessage returns the next message to deliver: a claimed one, else the
// oldest interrupt, else the oldest message (see headMessagesQuery).
func (s *Store) HeadMessage(sessionID string) (InboxMessage, bool, error) {
	msg := InboxMessage{SessionID: sessionID}
	var sentAt, claimedAt int64
	err := s.queryRow(s.read(), `
SELECT id, sender_id, sender_name, body, fingerprint, interrupt, sent_at, claimed_at
  FROM session_inbox
 WHERE session_id = ? AND delivered_at = 0
 ORDER BY claimed_at = 0, interrupt = 0, id LIMIT 1`, sessionID).
		Scan(&msg.ID, &msg.SenderID, &msg.SenderName, &msg.Body, &msg.Fingerprint, &msg.Interrupt, &sentAt, &claimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxMessage{}, false, nil
	}
	if err != nil {
		return InboxMessage{}, false, err
	}
	msg.SentAt = decodeTime(sentAt)
	msg.ClaimedAt = decodeTime(claimedAt)
	return msg, true, nil
}

// ClaimMessage takes ownership of one message before it is typed. A
// concurrent append cannot invalidate this compare-and-set the way it can
// invalidate the pending-input one, because the guard is a single row.
func (s *Store) ClaimMessage(id int64, at time.Time) (bool, error) {
	res, err := s.exec(s.db,
		`UPDATE session_inbox SET claimed_at = ? WHERE id = ? AND claimed_at = 0 AND delivered_at = 0`,
		encodeTime(at), id)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected == 1, err
}

// UnclaimMessage gives back a claim whose paste never went out, so the
// message is queued again exactly as it was. It touches only an undelivered
// message still holding the claim stamped at claimedAt. A claim taken again
// since then belongs to someone else.
func (s *Store) UnclaimMessage(id int64, claimedAt time.Time) (bool, error) {
	res, err := s.exec(s.db,
		`UPDATE session_inbox SET claimed_at = 0 WHERE id = ? AND claimed_at = ? AND delivered_at = 0`,
		id, encodeTime(claimedAt))
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected == 1, err
}

func (s *Store) MarkDelivered(id int64, at time.Time) error {
	_, err := s.MarkDeliveredFirst(id, at)
	return err
}

// MarkDeliveredFirst records a delivery and reports whether this call is
// the one that recorded it: false for a message already marked delivered,
// so whatever follows a delivery happens once however often it is marked.
func (s *Store) MarkDeliveredFirst(id int64, at time.Time) (bool, error) {
	return s.MarkDeliveredPrompt(id, at, "")
}

// MarkDeliveredPrompt keeps an optional digest of the submitted prompt beside
// the delivery. It is used only by the board's conversation view.
func (s *Store) MarkDeliveredPrompt(id int64, at time.Time, digest string) (bool, error) {
	res, err := s.exec(s.db,
		`UPDATE session_inbox SET delivered_at = ?, conversation_digest = ? WHERE id = ? AND delivered_at = 0`,
		encodeTime(at), digest, id)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected == 1, err
}

// MarkDropped retires a message that never reached the pane. It leaves the
// queue exactly as a delivered one does, since delivery is at most once and
// nothing may retype it, and dropped_at is what tells its sender the
// difference.
// ForwardInbox re-addresses a retired session's undelivered messages to the
// session that replaced it, and reports how many moved.
//
// A restart destroys a conversation, not the goal, and a message queued for
// the old worker was sent to whoever holds that goal now. Left where it was,
// it would sit against a dead row forever -- a child's report to a parent that
// was restarted mid-run is the case this was written for.
//
// A claimed-but-undelivered message moves too, and its claim is cleared. The
// claim exists so one instruction is not typed twice into one conversation;
// the conversation it might have reached is being thrown away, so the risk it
// guards against cannot happen, and the alternative is losing a report nobody
// can recover.
func (s *Store) ForwardInbox(fromSessionID, toSessionID string) (int64, error) {
	if fromSessionID == "" || toSessionID == "" || fromSessionID == toSessionID {
		return 0, nil
	}
	res, err := s.exec(s.db, `
UPDATE session_inbox SET session_id = ?, claimed_at = 0
 WHERE session_id = ? AND delivered_at = 0 AND dropped_at = 0`,
		toSessionID, fromSessionID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) MarkDropped(id int64, at time.Time) error {
	stamp := encodeTime(at)
	_, err := s.exec(s.db,
		`UPDATE session_inbox SET delivered_at = ?, dropped_at = ? WHERE id = ? AND delivered_at = 0`,
		stamp, stamp, id)
	return err
}

// Withdraw drops what one sender still has queued for a session: every
// such message, or with a subject only the ones on it, and reports how many
// that was. A claimed message is left alone, as supersession leaves it: its
// paste is already on the way to the pane. A withdrawn message reads as
// dropped, never as delivered.
func (s *Store) Withdraw(sessionID, senderID, subject string, at time.Time) (int, error) {
	return withdrawInbox(s.db, sessionID, senderID, subject, at)
}

func withdrawInbox(db execer, sessionID, senderID, subject string, at time.Time) (int, error) {
	stamp := encodeTime(at)
	res, err := db.Exec(`
UPDATE session_inbox SET delivered_at = ?, dropped_at = ?
 WHERE session_id = ? AND sender_id = ? AND (? = '' OR subject = ?)
   AND delivered_at = 0 AND claimed_at = 0`,
		stamp, stamp, sessionID, senderID, subject, subject)
	if err != nil {
		return 0, err
	}
	dropped, err := res.RowsAffected()
	return int(dropped), err
}

// MarkRead uses any send back to acknowledge the delivered messages from
// that sender. Explicit replies use their own link in the inbox.
func (s *Store) MarkRead(sessionID, senderID string, at time.Time) error {
	_, err := s.exec(s.db, `
UPDATE session_inbox SET read_at = ?
 WHERE session_id = ? AND sender_id = ? AND delivered_at != 0 AND dropped_at = 0 AND read_at = 0`,
		encodeTime(at), sessionID, senderID)
	return err
}

// Message reads back one message for the session that sent it or the one
// that spawned its recipient, so either can confirm delivery without reading
// the recipient's screen. A coordinator owns what reaches its children, and
// otherwise could not tell whether another session's correction to one of
// them ever landed.
func (s *Store) Message(id int64, callerID string) (InboxMessage, error) {
	msg := InboxMessage{ID: id}
	var sentAt, claimedAt, deliveredAt, droppedAt, readAt int64
	err := s.queryRow(s.read(), `
SELECT i.session_id, i.sender_id, i.sender_name, i.body, i.fingerprint, i.subject, i.superseded_by, i.interrupt,
       i.sent_at, i.claimed_at, i.delivered_at, i.dropped_at, i.drop_reason, i.read_at, i.in_reply_to_message_id
  FROM session_inbox i LEFT JOIN sessions s ON s.id = i.session_id
 WHERE i.id = ? AND (i.sender_id = ? OR `+spawnerColumnOf("s")+` = ?)`, id, callerID, callerID).
		Scan(&msg.SessionID, &msg.SenderID, &msg.SenderName, &msg.Body, &msg.Fingerprint, &msg.Subject, &msg.SupersededBy, &msg.Interrupt,
			&sentAt, &claimedAt, &deliveredAt, &droppedAt, &msg.DropReason, &readAt, &msg.InReplyToMessageID)
	if err != nil {
		return InboxMessage{}, err
	}
	msg.SentAt = decodeTime(sentAt)
	msg.ClaimedAt = decodeTime(claimedAt)
	msg.DeliveredAt = decodeTime(deliveredAt)
	msg.DroppedAt = decodeTime(droppedAt)
	msg.ReadAt = decodeTime(readAt)
	return msg, nil
}

// ExplicitReply returns the first still-valid reply to an already authorized
// original message. An admitted reply counts immediately: the original
// sender may be parked in an MCP wait that must return before it can type in.
func (s *Store) ExplicitReply(original InboxMessage) (InboxMessage, bool, error) {
	reply := InboxMessage{SenderID: original.SessionID, SessionID: original.SenderID, InReplyToMessageID: original.ID}
	err := s.queryRow(s.read(), `
SELECT id, body
  FROM session_inbox
 WHERE in_reply_to_message_id = ? AND in_reply_to_message_id != 0
   AND sender_id = ? AND session_id = ? AND dropped_at = 0 AND superseded_by = 0
 ORDER BY id LIMIT 1`, original.ID, reply.SenderID, reply.SessionID).Scan(&reply.ID, &reply.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxMessage{}, false, nil
	}
	if err != nil {
		return InboxMessage{}, false, err
	}
	return reply, true, nil
}

// QueuedCount is how many messages a session has waiting, which the sender
// reports as a queue position and the list view shows as a badge.
func (s *Store) QueuedCount(sessionID string) (int, error) {
	var queued int
	err := s.queryRow(s.read(),
		`SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND delivered_at = 0`,
		sessionID).Scan(&queued)
	return queued, err
}

// QueuePosition is where message id stands in sessionID's queue, 1 being
// next, in the order HeadMessages delivers: claimed messages, then
// interrupts, then the rest, each oldest first.
func (s *Store) QueuePosition(sessionID string, id int64) (int, error) {
	var position int
	err := s.queryRow(s.read(), `
SELECT COUNT(*) FROM session_inbox q, session_inbox m
 WHERE m.id = ? AND q.session_id = ? AND q.delivered_at = 0
   AND (q.claimed_at != 0) * 4 + (q.interrupt != 0) * 2 + (q.id <= m.id)
       >= (m.claimed_at != 0) * 4 + (m.interrupt != 0) * 2 + 1`,
		id, sessionID).Scan(&position)
	return position, err
}

// HandoffFrom reports the messages from one sender that a session's status,
// written at statusAt, cannot describe yet: still queued, or typed in since.
func (s *Store) HandoffFrom(sessionID, senderID string, statusAt time.Time) (queued, typedSince bool, err error) {
	err = s.queryRow(s.read(), `
SELECT EXISTS(SELECT 1 FROM session_inbox WHERE session_id = ? AND sender_id = ? AND delivered_at = 0),
       EXISTS(SELECT 1 FROM session_inbox WHERE session_id = ? AND sender_id = ? AND dropped_at = 0 AND delivered_at > ?)`,
		sessionID, senderID, sessionID, senderID, encodeTime(statusAt)).Scan(&queued, &typedSince)
	return queued, typedSince, err
}

// Queued is what one session has waiting, and how much of it its own
// children sent.
//
// The split is for a session stopped on a dialog of its own, which takes no
// message until its user answers: the board says what that dialog is
// holding back, so the user can see a child is stuck behind it.
type Queued struct {
	// Total is every undelivered message, the row's inbox badge.
	Total int
	// ChildDialogs are the children whose dialog the board relayed and the
	// session has not been handed, one entry per child.
	ChildDialogs []string
	// ChildReports is everything else the session's children sent, less
	// quiet rests: one of those starts no delivery, so it is not what the
	// dialog is holding back.
	ChildReports int
	// Others is what anyone else sent, quiet rests left out the same way.
	Others int
}

// QueuedCounts is every session's queue in one query, for the poller's
// per-tick refresh. A sender is a child when the recipient tracks it
// (TrackerOf), read off the sender's row so a child archived since it
// reported still counts as one.
func (s *Store) QueuedCounts() (map[string]Queued, error) {
	if !tracing.Enabled() {
		return s.queuedCounts()
	}
	start := time.Now()
	counts, err := s.queuedCounts()
	recordOp("store.QueuedCounts", start, err, false, tracing.Attr{Key: "rows", Value: len(counts)})
	return counts, err
}

func (s *Store) queuedCounts() (map[string]Queued, error) {
	rows, err := s.query(s.read(), `
SELECT q.session_id, q.sender_id, COUNT(*), SUM(q.subject = ?), SUM(substr(q.subject, 1, ?) = ?), c.id IS NOT NULL
  FROM session_inbox AS q
  LEFT JOIN sessions AS c
    ON c.id = q.sender_id AND c.parent_id != '' AND `+spawnerColumnOf("c")+` = q.session_id
 WHERE q.delivered_at = 0
 GROUP BY q.session_id, q.sender_id`,
		ChildDialogSubject, len(quietRestPrefix), quietRestPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]Queued{}
	for rows.Next() {
		var id, sender string
		var count, dialogs, quiet int
		var child bool
		if err := rows.Scan(&id, &sender, &count, &dialogs, &quiet, &child); err != nil {
			return nil, err
		}
		queued := counts[id]
		queued.Total += count
		switch {
		case !child:
			queued.Others += count - quiet
		case dialogs > 0:
			queued.ChildDialogs = append(queued.ChildDialogs, sender)
			queued.ChildReports += count - dialogs - quiet
		default:
			queued.ChildReports += count - quiet
		}
		counts[id] = queued
	}
	return counts, rows.Err()
}

// PruneInbox drops delivered messages past their retention window; the
// undelivered ones are the queue and are never swept.
func (s *Store) PruneInbox(before time.Time) error {
	if !tracing.Enabled() {
		_, err := s.pruneInbox(before)
		return err
	}
	start := time.Now()
	// How many rows a sweep deleted is what makes this span readable. It
	// runs on one pass in three hundred and that pass waits for it, so the
	// sweep that finally found a month of delivered messages has to be
	// tellable from the ones that found none, rather than arriving as a
	// single pass that was inexplicably slow.
	deleted, err := s.pruneInbox(before)
	recordOp("store.PruneInbox", start, err, true, tracing.Attr{Key: "rows", Value: deleted})
	return err
}

func (s *Store) pruneInbox(before time.Time) (int64, error) {
	res, err := s.exec(s.db,
		`DELETE FROM session_inbox WHERE delivered_at != 0 AND delivered_at < ?`,
		encodeTime(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReportsTo is what other sessions have sent this one, newest first.
//
// A child that finishes reports back to its parent through the inbox, so this
// is the only record of what a fan-out actually produced -- the pane that
// said it has usually been archived by the time anybody looks.
//
// Messages from a person are not reports and are left out: sender_id is empty
// for those, and a parent's screen is asking what its children did.
func (s *Store) ReportsTo(sessionID string, limit int) ([]InboxMessage, error) {
	if sessionID == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := s.query(s.read(), `
SELECT id, sender_id, sender_name, body, sent_at, delivered_at
  FROM session_inbox
 WHERE session_id = ? AND sender_id != ''
 ORDER BY sent_at DESC, id DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InboxMessage
	for rows.Next() {
		msg := InboxMessage{SessionID: sessionID}
		var sentAt, deliveredAt int64
		if err := rows.Scan(&msg.ID, &msg.SenderID, &msg.SenderName, &msg.Body,
			&sentAt, &deliveredAt); err != nil {
			return nil, err
		}
		msg.SentAt, msg.DeliveredAt = decodeTime(sentAt), decodeTime(deliveredAt)
		out = append(out, msg)
	}
	return out, rows.Err()
}

// InboxFilter narrows Inbox.
type InboxFilter struct {
	// SenderID keeps one sender's messages; empty keeps every sender's.
	SenderID string
	// Pending keeps only undelivered messages when true, only delivered ones
	// when false, and both when nil.
	Pending *bool
	// OperatorVoiced keeps only messages queued in the operator's voice, so a
	// limit counts those rather than the traffic around them.
	OperatorVoiced bool
	Limit          int
}

// Inbox is what a session has been sent, newest first. Dropped messages,
// superseded ones among them, never reached the session and are left out;
// delivered ones last until PruneInbox sweeps them.
func (s *Store) Inbox(sessionID string, filter InboxFilter) ([]InboxMessage, error) {
	if sessionID == "" || filter.Limit <= 0 {
		return nil, nil
	}
	query := `
SELECT id, sender_id, sender_name, body, subject, sent_at, delivered_at
  FROM session_inbox
 WHERE session_id = ? AND dropped_at = 0 AND superseded_by = 0`
	args := []any{sessionID}
	if filter.SenderID != "" {
		query += ` AND sender_id = ?`
		args = append(args, filter.SenderID)
	}
	if filter.OperatorVoiced {
		query += ` AND substr(sender_id, 1, ?) = ?`
		args = append(args, len(operatorVoicedPrefix), operatorVoicedPrefix)
	}
	if filter.Pending != nil {
		if *filter.Pending {
			query += ` AND delivered_at = 0`
		} else {
			query += ` AND delivered_at != 0`
		}
	}
	query += ` ORDER BY sent_at DESC, id DESC LIMIT ?`
	args = append(args, filter.Limit)
	rows, err := s.query(s.read(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InboxMessage
	for rows.Next() {
		msg := InboxMessage{SessionID: sessionID}
		var sentAt, deliveredAt int64
		if err := rows.Scan(&msg.ID, &msg.SenderID, &msg.SenderName, &msg.Body, &msg.Subject,
			&sentAt, &deliveredAt); err != nil {
			return nil, err
		}
		msg.SentAt, msg.DeliveredAt = decodeTime(sentAt), decodeTime(deliveredAt)
		out = append(out, msg)
	}
	return out, rows.Err()
}

// ChildRestSubject labels the board's own notice that a child has come to
// rest, so a child that stops, is restarted and stops again leaves its
// parent one current notice rather than a queue of stale ones.
func ChildRestSubject(childID string) string { return "child-rest:" + childID }

const quietRestPrefix = "child-rest-quiet:"

// QuietChildRestSubject labels a child-rest notice that is news but not worth
// a turn of its own: a child that ended its turn with background work still
// running. Such a notice is never a queue's head, so it wakes nobody; it goes
// in beside the next message its recipient is given (see the poller's
// coalescing), and a later rest from the same child replaces it.
func QuietChildRestSubject(childID string) string { return quietRestPrefix + childID }

// ChildRestNotice reports whether subject marks the board's notice that a
// child came to rest, loud or quiet.
func ChildRestNotice(subject string) bool {
	return strings.HasPrefix(subject, "child-rest:") || Quiet(subject)
}

// Quiet reports whether subject marks a notice that waits to ride along with
// another delivery rather than being typed in on its own.
func Quiet(subject string) bool { return strings.HasPrefix(subject, quietRestPrefix) }

// Pending reports whether senderID still has an unclaimed, undelivered
// message on subject queued for sessionID.
func (s *Store) Pending(sessionID, senderID, subject string) (bool, error) {
	return inboxPending(s.db, sessionID, senderID, subject)
}

func inboxPending(db execer, sessionID, senderID, subject string) (bool, error) {
	var n int
	err := db.QueryRow(`
SELECT COUNT(*) FROM session_inbox
 WHERE session_id = ? AND sender_id = ? AND subject = ? AND delivered_at = 0 AND claimed_at = 0`,
		sessionID, senderID, subject).Scan(&n)
	return n > 0, err
}
