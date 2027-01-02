package store

import "github.com/usestring/gate-inbox/internal/status"

// A dead row used to say only that the pane had gone. Writing it dead
// replaces the status the row held and last_status_at with it, so a child
// that had finished its turn and one cut off in the middle of it by a reboot
// read the same afterwards. The child sweep took any delivered message from
// the child as its final report, and on 2027-01-01 a reboot filed eight
// children that had sent an interim update and were still working.
//
// So every write that can set a row dead records, in the same statement,
// whether the agent it ends was at rest: exited_at_rest holds that agent's
// launch when the row read idle or finished as it went dead, and any write
// to a live status clears it. It is read against the row's launch, so a
// value left by an earlier life, or by an older build that writes statuses
// without naming the column, never counts for the agent now in the row.

// sessionLaunch is a sessions row's LaunchTime in SQL.
const sessionLaunch = `CASE WHEN agent_launched_at = 0 THEN created_at ELSE agent_launched_at END`

// exitedAtRestSet is the SET clause that keeps exited_at_rest in step with a
// status write whose new status is the SQL expression newStatus, or "" on a
// database that has not applied migration 00016. The right-hand side reads
// the row as it was before the write, which is what makes this work: the
// status it checks is the one being replaced.
func (s *Store) exitedAtRestSet(newStatus string) string {
	if !s.hasExitedAtRest() {
		return ""
	}
	return `, exited_at_rest = CASE
			WHEN ` + newStatus + ` != '` + status.Dead + `' THEN 0
			WHEN status IN ('` + status.Idle + `', '` + status.Finished + `') THEN ` + sessionLaunch + `
			ELSE exited_at_rest END`
}

// hasExitedAtRest is whether migration 00016 has given sessions its
// exited_at_rest column. A board held by live older builds runs without it
// until they exit; meanwhile the child sweep files exited children on the
// window alone.
func (s *Store) hasExitedAtRest() bool {
	if s.exitedAtRest.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM pragma_table_info('sessions') WHERE name = 'exited_at_rest'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.exitedAtRest.Store(true)
	return true
}
