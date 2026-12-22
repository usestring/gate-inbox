package store

import (
	"fmt"
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
)

// Retiring a child whose finish its spawner has already taken in.
//
// The exited-child sweep in AutoArchivableChildren files what has already
// stopped. A child that finished its turn still has an agent in its pane, and
// ending one because it came to rest is how eight working children of one
// parent were killed on 2026-09-11. What makes a finished child safe to end
// is not the rest itself but the spawner having taken it in and then left it
// alone: the rest notice was typed into the spawner's prompt, or the spawner
// read or waited on the child after it finished, and nothing has moved since.
//
// Absorption is measured against the child's current rest. A notice or a read
// from an earlier turn says nothing about this one, so both have to be no
// older than last_status_at, which every status change moves forward. A
// spawner that sends a follow-up puts the child back to work, and that moves
// it too.
//
// A dropped notice is not absorption. Retiring one stamps delivered_at so the
// queue treats it as spent, and the spawner never saw it; counting it here
// would file a child whose result nobody received, which is what turning
// automatic messages off would otherwise do on every board restart.
//
// A hibernated child is owed the same. Hibernation ends the agent of a child
// at rest and writes its row dead, which takes it out of the finished test,
// and the exited-child sweep leaves hibernated rows alone on purpose (see
// AutoArchivableChildren). Hibernation's grace is shorter than this one, so a
// finished child usually goes to sleep before it can be retired. Hibernation
// records the rest it ended along with the end (see RecordEnd), and a
// hibernated child is measured against that instead. It counts only while the
// recorded end is about the agent the row holds now and the row is still in
// the hibernated set and not parked. A child that was working when it was
// ended has no rest recorded, so it never qualifies, and neither does one with
// anything typed into it after it came to rest: a follow-up it never got to
// act on.

// RetirableChild is a finished child whose spawner has taken in the finish,
// with when it did.
type RetirableChild struct {
	ID         string
	AbsorbedAt time.Time
	// Via says which fact counted: the rest notice delivered, or the spawner
	// reading or waiting on the child.
	Via string
	// Hibernated is a child hibernation already ended: its row reads dead
	// and there is no pane left to stop, only the row to file.
	Hibernated bool
}

const (
	// AbsorbedByNotice is a finish whose rest notice reached the spawner.
	AbsorbedByNotice = "rest notice delivered to its spawner"
	// AbsorbedByRead is a finish the spawner read or waited on.
	AbsorbedByRead = "spawner read or waited on it after it finished"
	// AbsorbedBySpawnerGone is a finish with nobody left to take it in: the
	// spawner's row is deleted, archived or dead. On 2026-10-12 one such
	// child had sat finished for 217 hours with its agent still running.
	// A dead spawner counts from when it died, not from the finish: a
	// restart in place (an account switch, a grant) reads dead between
	// ending the pane and relaunching it, and counting from the finish
	// archived every finished child of a parent that was only restarting.
	AbsorbedBySpawnerGone = "its spawner is gone"
)

// RetirableChildren is every finished or idle child whose spawner took in the finish
// at or before cutoff, which is the grace window already applied, and every
// hibernated child that had come to rest and whose spawner took in that rest.
//
// Left out, whatever else holds: a child its spawner asked to keep, a pane the
// manager adopted rather than started, and a child with a message queued for
// it that it has not read yet -- the follow-up the grace window is there for.
// Whether it has live children of its own is the caller's to check, since that
// needs the whole tree and the caller already holds it.
func (s *Store) RetirableChildren(cutoff time.Time) ([]RetirableChild, error) {
	// Read before the query: the store shares one connection.
	hibernated, err := s.Hibernated()
	if err != nil {
		return nil, err
	}
	parked, err := s.Parked()
	if err != nil {
		return nil, fmt.Errorf("read parked set: %w", err)
	}
	// rest_at is when the child came to rest: last_status_at while it is
	// still finished or idle, and for a dead row the rest its hibernation
	// recorded, or zero for any other end.
	rows, err := s.query(s.read(),
		`SELECT s.id, s.status, s.ended_launch, s.agent_launched_at, s.created_at,
		        COALESCE((
		          SELECT MIN(i.delivered_at) FROM session_inbox i
		          WHERE i.session_id = `+spawnerColumnOf("s")+` AND i.sender_id = s.id
		            AND i.subject = ? || s.id
		            AND i.delivered_at != 0 AND i.dropped_at = 0
		            AND i.sent_at >= s.rest_at
		        ), 0) AS noticed,
		        CASE WHEN s.spawner_read_at >= s.rest_at THEN s.spawner_read_at ELSE 0 END AS seen,
		        CASE WHEN NOT EXISTS (
		          SELECT 1 FROM sessions p
		          WHERE p.id = `+spawnerColumnOf("s")+` AND p.archived = 0
		        ) THEN s.rest_at ELSE COALESCE((
		          SELECT MAX(s.rest_at, p.last_status_at) FROM sessions p
		          WHERE p.id = `+spawnerColumnOf("s")+` AND p.status = ?
		        ), 0) END AS orphaned
		 FROM (
		   SELECT r.id, r.status, r.parent_id, r.spawned_by, r.spawner_read_at,
		          r.agent_launched_at, r.created_at,
		          CASE WHEN r.status = ? THEN COALESCE(e.rested_at, 0) ELSE r.last_status_at END AS rest_at,
		          COALESCE(e.launched, 0) AS ended_launch
		   FROM sessions r
		   LEFT JOIN session_ends e ON e.session_id = r.id AND e.reason = ?
		   WHERE r.parent_id != '' AND r.archived = 0
		     AND r.status IN (?, ?, ?)
		     AND r.keep_child = 0
		     AND r.tmux_pane_id = ''
		 ) s
		 WHERE s.rest_at != 0
		   AND NOT EXISTS (
		     SELECT 1 FROM session_inbox q
		     WHERE q.session_id = s.id AND q.delivered_at = 0
		       AND q.dropped_at = 0 AND q.superseded_by = 0
		   )
		   AND (s.status != ? OR NOT EXISTS (
		     SELECT 1 FROM session_inbox d
		     WHERE d.session_id = s.id AND d.delivered_at >= s.rest_at AND d.dropped_at = 0
		   ))
		 ORDER BY s.id`,
		ChildRestSubject(""), status.Dead,
		status.Dead, EndHibernated, status.Finished, status.Idle, status.Dead,
		status.Dead)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	limit := encodeTime(cutoff)
	var children []RetirableChild
	for rows.Next() {
		var id, state string
		var endedLaunch, agentLaunched, created, noticed, read, orphaned int64
		if err := rows.Scan(&id, &state, &endedLaunch, &agentLaunched, &created, &noticed, &read, &orphaned); err != nil {
			return nil, err
		}
		asleep := state == status.Dead
		if asleep {
			// The recorded end has to be about the agent the row holds now,
			// and the row still hibernating rather than parked or woken.
			ended := SessionEnd{Reason: EndHibernated, Launched: decodeTime(endedLaunch)}
			row := Session{AgentLaunchedAt: decodeTime(agentLaunched), CreatedAt: decodeTime(created)}
			if !ended.Matches(row) || !slices.Contains(hibernated, id) || slices.Contains(parked, id) {
				continue
			}
		}
		at, via := noticed, AbsorbedByNotice
		if read != 0 && (at == 0 || read < at) {
			at, via = read, AbsorbedByRead
		}
		if orphaned != 0 && (at == 0 || orphaned < at) {
			at, via = orphaned, AbsorbedBySpawnerGone
		}
		if at == 0 || at > limit {
			continue
		}
		children = append(children, RetirableChild{ID: id, AbsorbedAt: decodeTime(at), Via: via, Hibernated: asleep})
	}
	return children, rows.Err()
}

// SetKeepChild marks a child as one its spawner wants kept, so no automatic
// cleanup files it away, or clears the mark.
func (s *Store) SetKeepChild(id string, keep bool) error {
	res, err := s.exec(s.db, `UPDATE sessions SET keep_child = ? WHERE id = ?`, boolToInt(keep), id)
	if err != nil {
		return err
	}
	return requireRow(res, id)
}

// KeepChild reports whether the spawner asked to keep id.
func (s *Store) KeepChild(id string) (bool, error) {
	var keep int
	if err := s.queryRow(s.read(), `SELECT keep_child FROM sessions WHERE id = ?`, id).Scan(&keep); err != nil {
		return false, err
	}
	return keep != 0, nil
}

// SpawnerRead is the child row a spawner's read or wait reported: which
// child, who it named as the child's spawner, and the child's last_status_at
// at the time, which is the generation of the rest the spawner saw.
type SpawnerRead struct {
	ChildID      string
	SpawnerID    string
	LastStatusAt time.Time
}

// NoteSpawnerRead records that a spawner read or waited on its child at at.
// Only a finished child is stamped: a read of a child mid-turn is progress,
// not the finish being taken in. Nothing is recorded unless the row is still
// the one the read saw, finished, with the same last_status_at and spawner: a
// child that worked and finished again since, or was handed to another
// spawner, has a rest this read did not show.
//
// The same read retires the rest notice still on its way to the spawner. That
// notice says only that the child's turn ended, which the read has just
// shown, and typing it in afterwards costs the spawner a turn of its own: a
// parent parked on wait_for_session is woken by the wait, then woken again
// by the notice as soon as the wait's tool call ends. A notice the poller has
// claimed is mid-delivery and is left to it. The retired row keeps its body
// and drop reason until the inbox sweep, and the child's row on the board
// still reads finished, so nothing the operator sees is lost. The pending
// relay is dropped in the same transaction, because the poller saves
// a rest together with the status this read saw, so it can be queued at any
// pass after the read. The subjects matched are the board's own: send_session
// refuses them to agents (see ChildRestNotice).
func (s *Store) NoteSpawnerRead(seen SpawnerRead, at time.Time) error {
	if seen.ChildID == "" || seen.SpawnerID == "" || seen.LastStatusAt.IsZero() {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stamp := encodeTime(at)
	res, err := tx.Exec(`
UPDATE sessions SET spawner_read_at = ?
 WHERE id = ? AND status = ? AND last_status_at = ? AND `+spawnerColumnOf("sessions")+` = ?`,
		stamp, seen.ChildID, status.Finished, encodeTime(seen.LastStatusAt), seen.SpawnerID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.Exec(`
DELETE FROM child_rests WHERE child_id = ? AND parent_id = ?`, seen.ChildID, seen.SpawnerID); err != nil {
		return err
	}
	res, err = tx.Exec(`
UPDATE session_inbox
   SET delivered_at = ?, dropped_at = ?, drop_reason = ?
 WHERE sender_id = ? AND subject IN (? || sender_id, ? || sender_id)
   AND session_id = ? AND delivered_at = 0 AND claimed_at = 0`,
		stamp, stamp, DropSpawnerRead, seen.ChildID, ChildRestSubject(""), QuietChildRestSubject(""), seen.SpawnerID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		logging.Info("retired a rest notice its spawner already read", "session", seen.ChildID, "notices", n)
	}
	return nil
}

// DropSpawnerRead is the drop reason of a rest notice retired because its
// spawner read or waited on the finished child first.
const DropSpawnerRead = "spawner already read this rest"

// Descendants is every row under id by ownership rather than by drawing:
// what id spawned, what those spawned, and so on, nearest first. parent_id is
// one level deep on purpose, so a grandchild is filed under the root and only
// spawned_by says whose it is; see spawner.go. A detached spawn is nobody's
// descendant, so archiving its creator leaves it running.
func Descendants(sessions []Session, id string) []Session {
	byOwner := make(map[string][]Session, len(sessions))
	for _, sess := range sessions {
		if owner := TrackerOf(sess); owner != "" {
			byOwner[owner] = append(byOwner[owner], sess)
		}
	}
	var out []Session
	visited := map[string]bool{id: true}
	frontier := []string{id}
	for len(frontier) > 0 {
		var next []string
		for _, owner := range frontier {
			for _, kid := range byOwner[owner] {
				if visited[kid.ID] {
					continue
				}
				visited[kid.ID] = true
				out = append(out, kid)
				next = append(next, kid.ID)
			}
		}
		frontier = next
	}
	return out
}
