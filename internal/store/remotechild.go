package store

import (
	"time"
)

// Sessions this board's sessions launched on a worker.
//
// The child lives on the worker's board; this board keeps only the pointer a
// parent needs to reach it again: which host, under which id, and that this
// parent asked for it. Nothing here draws or sweeps the row, and a worker
// answers only for the sessions this board's grant launched, so a pointer
// that outlives its child costs a refused read, never a wrong one.
var remoteChildTables = []string{
	`CREATE TABLE IF NOT EXISTS remote_children (
		parent_id  TEXT NOT NULL,
		host       TEXT NOT NULL,
		session_id TEXT NOT NULL,
		name       TEXT NOT NULL DEFAULT '',
		tool       TEXT NOT NULL DEFAULT '',
		directory  TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		settled_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (parent_id, host, session_id)
	)`,
}

// RemoteChild is one session a session on this board launched on a worker.
type RemoteChild struct {
	ParentID  string
	Host      string
	SessionID string
	Name      string
	Tool      string
	// Directory is where the worker started it, which its grant decides.
	Directory string
	CreatedAt time.Time
	// SettledAt is when the parent first saw the child finished or dead,
	// zero while it has not or since it moved again.
	SettledAt time.Time
}

// RecordRemoteChild notes that child.ParentID launched child on its host.
func (s *Store) RecordRemoteChild(child RemoteChild) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO remote_children
		(parent_id, host, session_id, name, tool, directory, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		child.ParentID, child.Host, child.SessionID, child.Name, child.Tool, child.Directory, child.CreatedAt.UnixMilli())
	return err
}

// RemoteChildrenOf is every session parentID launched on a worker, oldest
// first.
func (s *Store) RemoteChildrenOf(parentID string) ([]RemoteChild, error) {
	rows, err := s.db.Query(`SELECT parent_id, host, session_id, name, tool, directory, created_at, settled_at
		FROM remote_children WHERE parent_id = ? ORDER BY created_at, host, session_id`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []RemoteChild
	for rows.Next() {
		var child RemoteChild
		var created, settled int64
		if err := rows.Scan(&child.ParentID, &child.Host, &child.SessionID, &child.Name, &child.Tool, &child.Directory, &created, &settled); err != nil {
			return nil, err
		}
		child.CreatedAt = time.UnixMilli(created)
		if settled != 0 {
			child.SettledAt = time.UnixMilli(settled)
		}
		children = append(children, child)
	}
	return children, rows.Err()
}

// SettleRemoteChild keeps the first time child was seen settled, or clears
// it when at is zero.
func (s *Store) SettleRemoteChild(child RemoteChild, at time.Time) error {
	if at.IsZero() {
		_, err := s.db.Exec(`UPDATE remote_children SET settled_at = 0
			WHERE parent_id = ? AND host = ? AND session_id = ?`, child.ParentID, child.Host, child.SessionID)
		return err
	}
	_, err := s.db.Exec(`UPDATE remote_children SET settled_at = ?
		WHERE parent_id = ? AND host = ? AND session_id = ? AND settled_at = 0`,
		at.UnixMilli(), child.ParentID, child.Host, child.SessionID)
	return err
}
