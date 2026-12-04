package store

import "time"

// The token ledger: what Gate Inbox typed or returned into a session, and
// which idle sessions it woke. Rows are written by package tokentelemetry
// and read by `gate-inbox tokens`; they never leave this file.
//
// Neither table references sessions(id). A row outlives the session it
// names, which the archive sweep deletes a week after it ends, and the
// report still wants that week counted.
var tokenTables = []string{
	`CREATE TABLE IF NOT EXISTS token_events (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		at         INTEGER NOT NULL,
		feature    TEXT NOT NULL,
		detail     TEXT NOT NULL DEFAULT '',
		sender     TEXT NOT NULL DEFAULT '',
		receiver   TEXT NOT NULL DEFAULT '',
		message_id INTEGER NOT NULL DEFAULT 0,
		chars      INTEGER NOT NULL,
		tokens     INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS token_events_at ON token_events (at)`,
	`CREATE TABLE IF NOT EXISTS cache_wakes (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		at             INTEGER NOT NULL,
		receiver       TEXT NOT NULL,
		sender         TEXT NOT NULL DEFAULT '',
		feature        TEXT NOT NULL,
		message_id     INTEGER NOT NULL DEFAULT 0,
		idle_s         INTEGER NOT NULL,
		transcript     TEXT NOT NULL DEFAULT '',
		offset_bytes   INTEGER NOT NULL DEFAULT 0,
		state          INTEGER NOT NULL DEFAULT 0,
		cache_creation INTEGER NOT NULL DEFAULT 0,
		cache_read     INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS cache_wakes_at ON cache_wakes (at)`,
}

// TokenEvent is one injection: Chars of text a feature put in front of
// Receiver's model, and the Tokens that text is estimated to cost.
type TokenEvent struct {
	At        time.Time
	Feature   string
	Detail    string
	Sender    string
	Receiver  string
	MessageID int64
	Chars     int
	Tokens    int
}

// The states a cache wake moves through. A pending wake is waiting for the
// turn it caused to show up in the transcript.
const (
	WakePending  = 0
	WakeResolved = 1
	// WakeLost is a wake whose turn never turned up: the transcript went,
	// or the session never answered. It is counted, with no usage.
	WakeLost = 2
)

// CacheWake is a delivery into a session whose last turn was IdleFor ago,
// long enough that the prompt cache may have to be rebuilt. CacheCreation
// and CacheRead are the usage of the turn that delivery started, read from
// the transcript once that turn is written.
type CacheWake struct {
	ID            int64
	At            time.Time
	Receiver      string
	Sender        string
	Feature       string
	MessageID     int64
	IdleFor       time.Duration
	Transcript    string
	Offset        int64
	State         int
	CacheCreation int
	CacheRead     int
}

func (s *Store) RecordTokenEvents(events []TokenEvent) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO token_events
		(at, feature, detail, sender, receiver, message_id, chars, tokens) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, ev := range events {
		if _, err := stmt.Exec(encodeTime(ev.At), ev.Feature, ev.Detail, ev.Sender, ev.Receiver,
			ev.MessageID, ev.Chars, ev.Tokens); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) RecordCacheWake(w CacheWake) error {
	_, err := s.db.Exec(`INSERT INTO cache_wakes
		(at, receiver, sender, feature, message_id, idle_s, transcript, offset_bytes) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		encodeTime(w.At), w.Receiver, w.Sender, w.Feature, w.MessageID, int64(w.IdleFor/time.Second), w.Transcript, w.Offset)
	return err
}

// PendingCacheWakes lists unresolved wakes delivered before cutoff, oldest
// first.
func (s *Store) PendingCacheWakes(cutoff time.Time, limit int) ([]CacheWake, error) {
	rows, err := s.db.Query(`SELECT id, at, receiver, sender, feature, message_id, idle_s, transcript, offset_bytes
		FROM cache_wakes WHERE state = ? AND at < ? ORDER BY at LIMIT ?`, WakePending, encodeTime(cutoff), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CacheWake
	for rows.Next() {
		var w CacheWake
		var at, idle int64
		if err := rows.Scan(&w.ID, &at, &w.Receiver, &w.Sender, &w.Feature, &w.MessageID, &idle, &w.Transcript, &w.Offset); err != nil {
			return nil, err
		}
		w.At, w.IdleFor = decodeTime(at), time.Duration(idle)*time.Second
		out = append(out, w)
	}
	return out, rows.Err()
}

// SettleCacheWake records what became of a pending wake.
func (s *Store) SettleCacheWake(id int64, state, cacheCreation, cacheRead int) error {
	_, err := s.db.Exec(`UPDATE cache_wakes SET state = ?, cache_creation = ?, cache_read = ? WHERE id = ? AND state = ?`,
		state, cacheCreation, cacheRead, id, WakePending)
	return err
}

// TokenDay totals one feature's events on one UTC day.
type TokenDay struct {
	Day     string `json:"day"`
	Feature string `json:"feature"`
	Detail  string `json:"detail,omitempty"`
	Events  int    `json:"events"`
	Chars   int64  `json:"chars"`
	Tokens  int64  `json:"tokens"`
}

func (s *Store) TokenDays(since time.Time) ([]TokenDay, error) {
	rows, err := s.db.Query(`SELECT date(at / 1000000000, 'unixepoch') AS day, feature, detail,
			count(*), sum(chars), sum(tokens)
		FROM token_events WHERE at >= ? GROUP BY day, feature, detail ORDER BY day, sum(tokens) DESC`, encodeTime(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TokenDay
	for rows.Next() {
		var d TokenDay
		if err := rows.Scan(&d.Day, &d.Feature, &d.Detail, &d.Events, &d.Chars, &d.Tokens); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// WakeDay totals one UTC day's wakes of one idle bucket by one feature.
// Pending wakes are counted in Wakes and not in the usage sums.
type WakeDay struct {
	Day           string `json:"day"`
	Bucket        string `json:"bucket"`
	Feature       string `json:"feature"`
	Wakes         int    `json:"wakes"`
	Resolved      int    `json:"resolved"`
	CacheCreation int64  `json:"cache_creation"`
	CacheRead     int64  `json:"cache_read"`
}

func (s *Store) WakeDays(since time.Time) ([]WakeDay, error) {
	rows, err := s.db.Query(`SELECT date(at / 1000000000, 'unixepoch') AS day,
			CASE WHEN idle_s >= 3600 THEN '>1h' ELSE '>5m' END AS bucket, feature,
			count(*), sum(state = ?), sum(cache_creation), sum(cache_read)
		FROM cache_wakes WHERE at >= ? GROUP BY day, bucket, feature ORDER BY day, bucket, feature`,
		WakeResolved, encodeTime(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WakeDay
	for rows.Next() {
		var d WakeDay
		if err := rows.Scan(&d.Day, &d.Bucket, &d.Feature, &d.Wakes, &d.Resolved, &d.CacheCreation, &d.CacheRead); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// LedgerSize is how much the ledger holds. Bytes is an estimate: the
// text columns' lengths plus 40 bytes a row for the integers, the rowid and
// SQLite's record header, before the index on at.
type LedgerSize struct {
	Events      int64     `json:"events"`
	EventBytes  int64     `json:"event_bytes"`
	Wakes       int64     `json:"wakes"`
	WakeBytes   int64     `json:"wake_bytes"`
	OldestEvent time.Time `json:"oldest_event,omitzero"`
}

func (s *Store) TokenLedgerSize() (LedgerSize, error) {
	var size LedgerSize
	var oldest int64
	if err := s.db.QueryRow(`SELECT count(*), coalesce(sum(length(feature) + length(detail) + length(sender)
			+ length(receiver) + 40), 0), coalesce(min(at), 0) FROM token_events`).
		Scan(&size.Events, &size.EventBytes, &oldest); err != nil {
		return size, err
	}
	size.OldestEvent = decodeTime(oldest)
	err := s.db.QueryRow(`SELECT count(*), coalesce(sum(length(receiver) + length(sender) + length(feature)
			+ length(transcript) + 60), 0) FROM cache_wakes`).Scan(&size.Wakes, &size.WakeBytes)
	return size, err
}

func (s *Store) PruneTokenLedger(cutoff time.Time) error {
	at := encodeTime(cutoff)
	if _, err := s.db.Exec(`DELETE FROM token_events WHERE at < ?`, at); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM cache_wakes WHERE at < ?`, at)
	return err
}
