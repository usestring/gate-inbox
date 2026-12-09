package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Sessions another board launched here.
//
// A controller board launches a session on this worker over SSH, under one
// [remote_launch.<grant>] entry in this board's config. The row it gets is an
// ordinary top-level session: this board never saw the controller's session
// that asked for it, so it has no parent row to file it under, and inventing
// one would hand that row to every sweep and notice that walks real parents.
// remote_launches records the two facts this board does need instead: which
// grant launched the session, so a controller holding that grant's token can
// read and message it and nothing else, and which controller session asked,
// so the child's hook can tell that session's messages apart from any other
// sender and give them its parent's authority.
var remoteLaunchTables = []string{
	`CREATE TABLE IF NOT EXISTS remote_launches (
		session_id  TEXT PRIMARY KEY,
		grant_name  TEXT NOT NULL,
		parent_id   TEXT NOT NULL DEFAULT '',
		parent_name TEXT NOT NULL DEFAULT '',
		created_at  INTEGER NOT NULL
	)`,
}

// RemoteLaunch is one session a controller launched on this board.
type RemoteLaunch struct {
	SessionID string
	// Grant is the [remote_launch.<name>] whose token the launch carried.
	Grant string
	// ParentID and ParentName are the controller's session that asked for
	// the launch, empty when the operator launched it from the controller's
	// board. Only a launch with a parent can be messaged as its parent.
	ParentID, ParentName string
	CreatedAt            time.Time
}

// remoteParentPrefix starts the sender id of a message a controller's session
// sent to a child it launched here. Like HumanSenderID it is not a session id
// and cannot collide with one: ids are hex.
const remoteParentPrefix = "remote/"

// RemoteParentSenderID is the sender id this board queues a message under
// when parent, a session on the controller holding grant, sends it.
func RemoteParentSenderID(grant, parent string) string {
	return remoteParentPrefix + grant + "/" + parent
}

// RemoteParentSender reports whether senderID is a controller's session
// speaking to a child it launched here.
func RemoteParentSender(senderID string) bool {
	return strings.HasPrefix(senderID, remoteParentPrefix)
}

// RemoteParentOf is the sender id of sess's parent on a controller board, or
// "" when no controller session launched it.
func (s *Store) RemoteParentOf(sessionID string) (string, error) {
	launch, ok, err := s.RemoteLaunchOf(sessionID)
	if err != nil || !ok || launch.ParentID == "" {
		return "", err
	}
	return RemoteParentSenderID(launch.Grant, launch.ParentID), nil
}

// RecordRemoteLaunch notes that a controller launched sessionID here.
func (s *Store) RecordRemoteLaunch(launch RemoteLaunch) error {
	_, err := s.db.Exec(`INSERT INTO remote_launches (session_id, grant_name, parent_id, parent_name, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		launch.SessionID, launch.Grant, launch.ParentID, launch.ParentName, launch.CreatedAt.UnixMilli())
	return err
}

// ForgetRemoteLaunch removes the record of a launch that did not start.
func (s *Store) ForgetRemoteLaunch(sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM remote_launches WHERE session_id = ?`, sessionID)
	return err
}

// RemoteLaunchOf is the record of a controller's launch of sessionID. A
// session no controller launched, and a store opened read-only before any
// build that knows the table wrote to it, report false.
func (s *Store) RemoteLaunchOf(sessionID string) (RemoteLaunch, bool, error) {
	var launch RemoteLaunch
	var created int64
	err := s.db.QueryRow(`SELECT session_id, grant_name, parent_id, parent_name, created_at
		FROM remote_launches WHERE session_id = ?`, sessionID).
		Scan(&launch.SessionID, &launch.Grant, &launch.ParentID, &launch.ParentName, &created)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return RemoteLaunch{}, false, nil
	case err != nil && strings.Contains(err.Error(), "no such table"):
		return RemoteLaunch{}, false, nil
	case err != nil:
		return RemoteLaunch{}, false, err
	}
	launch.CreatedAt = time.UnixMilli(created)
	return launch, true, nil
}
