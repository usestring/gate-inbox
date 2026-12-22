package store

import "time"

// ConversationDelivery identifies a routine prompt the board submitted, within
// the lifetime of its inbox entry. It carries no approval or sender authority.
type ConversationDelivery struct {
	Digest                 string
	SenderName, Body       string
	ClaimedAt, DeliveredAt time.Time
}

// ConversationDeliveries reads the retained display metadata for one session.
// The inbox sweep removes it alongside the message it describes.
func (s *Store) ConversationDeliveries(sessionID string) ([]ConversationDelivery, error) {
	rows, err := s.query(s.read(), `
SELECT conversation_digest, sender_name, body, claimed_at, delivered_at
  FROM session_inbox
 WHERE session_id = ? AND conversation_digest != '' AND delivered_at != 0
   AND dropped_at = 0 AND superseded_by = 0`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationDelivery
	for rows.Next() {
		var d ConversationDelivery
		var claimed, delivered int64
		if err := rows.Scan(&d.Digest, &d.SenderName, &d.Body, &claimed, &delivered); err != nil {
			return nil, err
		}
		d.ClaimedAt, d.DeliveredAt = decodeTime(claimed), decodeTime(delivered)
		out = append(out, d)
	}
	return out, rows.Err()
}
