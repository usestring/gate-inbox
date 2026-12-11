package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

type NativeApproval struct {
	Version  string
	State    string
	Evidence string
}

const (
	NativeApprovalLive     = "live"
	NativeApprovalCleared  = "cleared"
	NativeApprovalAnswered = "answered"
	NativeApprovalExpired  = "expired"
	NativeApprovalUnknown  = "unknown"
)

func (s *Store) NativeApproval(sessionID, version string) (NativeApproval, error) {
	approval := NativeApproval{Version: version}
	err := s.queryRow(s.read(), `SELECT state, evidence FROM native_approvals
		WHERE session_id = ? AND version = ?`, sessionID, version).Scan(&approval.State, &approval.Evidence)
	if errors.Is(err, sql.ErrNoRows) {
		approval.State = NativeApprovalUnknown
		approval.Evidence = "no observation for this approval on this session"
		return approval, nil
	}
	return approval, err
}

// ObserveNativeApproval reconciles a live pane capture with the last version.
// An empty signature closes only a version that was actually observed.
func (s *Store) ObserveNativeApproval(sessionID, signature, absence string, at time.Time) (string, error) {
	var previous NativeApproval
	var seen int64
	var lastSignature string
	const latest = `SELECT version, state, signature, observed FROM native_approvals
		WHERE session_id = ? ORDER BY observed DESC, rowid DESC LIMIT 1`

	// Avoid taking SQLite's writer lock for sessions without an approval.
	if signature == "" {
		err := s.queryRow(s.read(), latest, sessionID).Scan(&previous.Version, &previous.State, &lastSignature, &seen)
		if errors.Is(err, sql.ErrNoRows) || err == nil && previous.State != NativeApprovalLive {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	err = tx.QueryRow(latest, sessionID).Scan(&previous.Version, &previous.State, &lastSignature, &seen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	stamp := at.UnixNano()
	if stamp <= seen {
		if signature != "" && signature == lastSignature && previous.State == NativeApprovalLive {
			return previous.Version, nil
		}
		return "", nil
	}

	if previous.State == NativeApprovalLive {
		switch {
		case signature == lastSignature:
			_, err := tx.Exec(`UPDATE native_approvals SET observed = ? WHERE session_id = ? AND version = ?`,
				stamp, sessionID, previous.Version)
			if err != nil {
				return "", err
			}
			return previous.Version, tx.Commit()
		case signature == "" && absence == "":
			return "", nil
		}
		state, evidence := NativeApprovalExpired, "a different live approval replaced this version"
		if signature == "" {
			state, evidence = NativeApprovalCleared, absence
		}
		if _, err := tx.Exec(`UPDATE native_approvals SET observed = ?, state = ?, evidence = ?
			WHERE session_id = ? AND version = ?`, stamp, state, evidence, sessionID, previous.Version); err != nil {
			return "", err
		}
	}
	if signature == "" {
		return "", tx.Commit()
	}

	var id [16]byte
	rand.Read(id[:])
	version := hex.EncodeToString(id[:])
	if _, err := tx.Exec(`INSERT INTO native_approvals (session_id, version, signature, observed, state)
		SELECT id, ?, ?, ?, ? FROM sessions WHERE id = ?`, version, signature, stamp, NativeApprovalLive, sessionID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM native_approvals WHERE session_id = ? AND version NOT IN
		(SELECT version FROM native_approvals WHERE session_id = ? ORDER BY observed DESC, rowid DESC LIMIT 8)`,
		sessionID, sessionID); err != nil {
		return "", err
	}
	return version, tx.Commit()
}

// MarkNativeApprovalAnswered records existing verified choice readback for the
// exact version captured before the answer.
func (s *Store) MarkNativeApprovalAnswered(sessionID, version string) error {
	_, err := s.exec(s.db, `UPDATE native_approvals SET state = ?, evidence = ?
		WHERE session_id = ? AND version = ?`, NativeApprovalAnswered,
		"Gate Inbox verified the selected option before submitting and saw the dialog clear", sessionID, version)
	return err
}
