package store

const lastDeliveredQuery = `
SELECT m.session_id, m.id, m.sender_id, m.sender_name, m.body, m.subject, m.delivered_at
  FROM (SELECT session_id, MAX(id) AS id FROM session_inbox
         WHERE delivered_at > 0 GROUP BY session_id) AS last
  JOIN session_inbox AS m ON m.id = last.id`

// LastDelivered is the most recent message typed into each session, keyed by
// session. Triage reads it to tell a finish the operator's work produced from
// one a board chore produced: a prompt-cache keep-alive starts a turn that
// ends in a fresh finish with nothing new in it.
//
// One query for the whole board, like HeadMessages, because the poll pass
// asks for it every pass.
func (s *Store) LastDelivered() (map[string]InboxMessage, error) {
	rows, err := s.query(s.read(), lastDeliveredQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	last := map[string]InboxMessage{}
	for rows.Next() {
		var msg InboxMessage
		var deliveredAt int64
		if err := rows.Scan(&msg.SessionID, &msg.ID, &msg.SenderID, &msg.SenderName,
			&msg.Body, &msg.Subject, &deliveredAt); err != nil {
			return nil, err
		}
		msg.DeliveredAt = decodeTime(deliveredAt)
		last[msg.SessionID] = msg
	}
	return last, rows.Err()
}
